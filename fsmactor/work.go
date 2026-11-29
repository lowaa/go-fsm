package fsmactor

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/lowaa/go-fsm"
)

// Runner gets each effect, in order, on the actor's goroutine. ctx is the
// actor's, cancelled at Close, for a quick effect that does I/O. Slow work
// goes through w, so the actor tracks it. Run may Post to the actor, but
// must not Call or Inspect it, which would wait for the goroutine Run is on.
type Runner[State comparable, Event, Ctx, Effect any] interface {
	Run(ctx context.Context, f Effect, w *Work[State, Event, Ctx])
}

// Work is how a Runner, AfterEvent or a Later starts work: slow work on
// goroutines, timers that post to the machine, and the owner's own work on
// the actor's goroutine. Everything it starts is tracked: Close cancels and
// stops it, and Done waits for it. After Close it starts nothing. It is safe
// for concurrent use.
type Work[State comparable, Event, Ctx any] struct {
	post  func(Event)
	clock Clock
	// between queues fn to run on the actor's goroutine, between events.
	between func(fn func(ctx context.Context, v fsm.View[State], c Ctx))

	mu sync.Mutex
	// ctx is the actor's, set when Run begins: nothing starts before.
	ctx     context.Context
	running int
	closed  bool
	done    chan struct{}
	ended   bool
	scopes  map[State][]*scopedJob
	timers  map[uint64]Timer
	lastKey uint64
	// cleanup is AfterScope's context: the actor's values, without its
	// cancellation, ended by endCleanup.
	cleanup    context.Context
	endCleanup context.CancelFunc
}

// scopedJob is one piece of GoScoped work: done is closed once it has
// returned, for AfterScope to wait on.
type scopedJob struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func newWork[State comparable, Event, Ctx any](clock Clock, post func(Event), between func(func(context.Context, fsm.View[State], Ctx))) *Work[State, Event, Ctx] {
	return &Work[State, Event, Ctx]{
		post: post, clock: clock, between: between, done: make(chan struct{}),
		scopes: map[State][]*scopedJob{}, timers: map[uint64]Timer{},
	}
}

// Go runs fn on a goroutine the actor tracks, under the actor's context. The
// event it returns, if ok, is posted to the actor, and dropped after Close.
func (w *Work[S, E, C]) Go(fn func(ctx context.Context) (ev E, ok bool)) {
	w.mu.Lock()
	ctx, ok := w.enterLocked()
	w.mu.Unlock()
	if ok {
		go w.run(ctx, fn, nil)
	}
}

// GoScoped is Go, with ctx cancelled as soon as scope is no longer active
// after an event: work for a state stops when the state is left. The actor
// checks after each event's Fire, so a scope exited and entered again within
// one Fire's chain of microsteps counts as still active.
//
// It is meant for the Runner, AfterEvent and a Later, on the actor's
// goroutine: the actor checks the scopes as each returns, so work started
// there for a scope that isn't active is cancelled at once. Started from any
// other goroutine, it is checked only at the actor's next event, AfterEvent
// or Later.
func (w *Work[S, E, C]) GoScoped(scope S, fn func(ctx context.Context) (ev E, ok bool)) {
	w.mu.Lock()
	ctx, ok := w.enterLocked()
	if !ok {
		w.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	job := &scopedJob{cancel: cancel, done: make(chan struct{})}
	w.scopes[scope] = append(w.scopes[scope], job)
	w.mu.Unlock()
	go w.run(ctx, fn, func() {
		cancel()
		w.unscope(scope, job)
		close(job.done)
	})
}

// AfterScope runs fn, tracked like Go, once every piece of work GoScoped
// started for scope before this call has returned: cleanup that must not race
// that work, such as removing a worktree a cancelled `git worktree add` may
// still be making. With none running, it starts at once.
//
// Once registered, fn runs even if the actor is closed while it waits, as the
// cleanup it does is still owed. So its ctx isn't the actor's, which Close
// cancels at once, but one with the actor's values that ends only when the
// ctx given to Close does, or at Done: `git worktree remove` still works
// during a Close, within its bound. Its event is dropped after Close.
func (w *Work[S, E, C]) AfterScope(scope S, fn func(ctx context.Context) (ev E, ok bool)) {
	w.mu.Lock()
	_, ok := w.enterLocked()
	ctx := w.cleanup
	var wait []chan struct{}
	if ok {
		for _, job := range w.scopes[scope] {
			wait = append(wait, job.done)
		}
	}
	w.mu.Unlock()
	if !ok {
		return
	}
	go func() {
		for _, done := range wait {
			<-done
		}
		w.run(ctx, fn, nil)
	}()
}

// After posts ev after d on the actor's clock. The timer is tracked and
// stopped at Close, and the Pending stops it sooner. Pair it with
// fsm.Generations, so a timer that fires after the machine has moved on is
// recognised as stale: a Stop can lose the race with the timer.
func (w *Work[S, E, C]) After(d time.Duration, ev E) *Pending {
	return w.later(d, func() { w.post(ev) })
}

// Pending is a timer After or Later armed.
type Pending struct{ stop func() bool }

// Stop prevents the timer's call, and reports whether it did. It is false
// when the call has reached the actor, or the actor has closed. An After's
// event may then be in the mailbox already, which is why the machine still
// guards against stale timeouts. Stop is safe from any goroutine, more than
// once, and on a nil or zero Pending, which stops nothing.
func (p *Pending) Stop() bool {
	if p == nil || p.stop == nil { // the zero value, as an owner's field starts
		return false
	}
	return p.stop()
}

// Later runs fn after d on the actor's clock: owner-side work, such as
// rewriting a record a commit hook couldn't save, after a backoff. fn runs on
// the actor's goroutine, between events, so it is ordered with the commit
// hook's writes and needs no lock. Nothing is posted to the machine: it isn't
// an event, so there is no Fire, no reply and no AfterEvent; a Later that
// changes what AfterEvent publishes, such as a saved-or-dirty flag, publishes
// it itself. It gets the current view and context, which it must not keep or
// change, and w, to schedule more, such as a longer backoff. The timer is
// tracked and stopped at Close, and the Pending stops it sooner. fn never
// begins once the loop has seen Close cancel the actor's context: one the loop
// has already begun finishes. Once the timer has fired, fn is queued like an
// event, so it waits behind events held for a retry, and Stop no longer
// prevents it. Like AfterEvent, fn may Post to the actor, but must not Call or
// Inspect it, which would wait for its own goroutine.
func (w *Work[S, E, C]) Later(d time.Duration, fn func(ctx context.Context, v fsm.View[S], c C, w *Work[S, E, C])) *Pending {
	return w.later(d, func() {
		w.between(func(ctx context.Context, v fsm.View[S], c C) { fn(ctx, v, c, w) })
	})
}

// later calls f after d, as a tracked timer. A timer's key in timers is
// what decides whether its call runs: whoever takes the key out first, the
// call, a Stop or Close, wins. The clock is called outside w.mu, so a clock
// may call f at once, or wait in Stop for an f that is running.
func (w *Work[S, E, C]) later(d time.Duration, f func()) *Pending {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return &Pending{stop: func() bool { return false }}
	}
	w.lastKey++
	key := w.lastKey
	w.timers[key] = nil // reserved: the call may come before AfterFunc returns
	w.running++         // so Done waits until the clock is done with
	w.mu.Unlock()
	defer w.exit()

	t := w.clock.AfterFunc(d, func() {
		if !w.fire(key) {
			return
		}
		defer w.exit()
		f()
	})

	w.mu.Lock()
	_, waiting := w.timers[key]
	if waiting {
		w.timers[key] = t
	}
	w.mu.Unlock()
	if !waiting { // closed before it was registered, or already called
		t.Stop()
	}
	return &Pending{stop: func() bool { return w.stopTimer(key) }}
}

// stopTimer prevents the call of timer key, unless the call or Close took
// the key first. The key is registered by then, as later returns the
// Pending only after.
func (w *Work[S, E, C]) stopTimer(key uint64) bool {
	w.mu.Lock()
	t, ok := w.timers[key]
	delete(w.timers, key)
	w.mu.Unlock()
	if ok {
		t.Stop()
	}
	return ok
}

// fire takes the timer's key and counts its call as running, unless a Stop
// or Close took the key first. Done waits for the calls that began.
func (w *Work[S, E, C]) fire(key uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.timers[key]; !ok {
		return false
	}
	delete(w.timers, key)
	_, ok := w.enterLocked()
	return ok
}

func (w *Work[S, E, C]) run(ctx context.Context, fn func(context.Context) (E, bool), after func()) {
	defer w.exit()
	if after != nil {
		// Deferred, so a scoped job counts as returned even if fn exits
		// through runtime.Goexit. It still runs after the outcome is posted,
		// so an AfterScope's event always follows the work's.
		defer after()
	}
	if ev, ok := fn(ctx); ok {
		w.post(ev)
	}
}

// start gives the work the actor's context, and counts the loop as running.
func (w *Work[S, E, C]) start(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ctx = ctx
	w.cleanup, w.endCleanup = context.WithCancel(context.WithoutCancel(ctx)) // #nosec G118 -- endLocked calls it at Done
	w.running++
}

// boundCleanup ends the cleanup context when ctx, Close's, is done. The
// returned func stops that, once Close has its answer.
func (w *Work[S, E, C]) boundCleanup(ctx context.Context) (stop func() bool) {
	w.mu.Lock()
	end := w.endCleanup
	w.mu.Unlock()
	if end == nil {
		return func() bool { return false }
	}
	return context.AfterFunc(ctx, end)
}

// cleanupOver ends the cleanup context now.
func (w *Work[S, E, C]) cleanupOver() {
	w.mu.Lock()
	end := w.endCleanup
	w.mu.Unlock()
	if end != nil {
		end()
	}
}

func (w *Work[S, E, C]) enterLocked() (context.Context, bool) {
	if w.closed || w.ctx == nil {
		return nil, false
	}
	w.running++
	return w.ctx, true
}

func (w *Work[S, E, C]) exit() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running--
	w.endLocked()
}

func (w *Work[S, E, C]) endLocked() {
	if w.closed && w.running == 0 && !w.ended {
		w.ended = true
		if w.endCleanup != nil {
			w.endCleanup()
		}
		close(w.done)
	}
}

func (w *Work[S, E, C]) unscope(scope S, job *scopedJob) {
	w.mu.Lock()
	defer w.mu.Unlock()
	jobs := slices.DeleteFunc(w.scopes[scope], func(j *scopedJob) bool { return j == job })
	if len(jobs) == 0 {
		delete(w.scopes, scope)
	} else {
		w.scopes[scope] = jobs
	}
}

// cancelExited cancels the scoped work of every scope that isn't active.
func (w *Work[S, E, C]) cancelExited(active func(S) bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for scope, jobs := range w.scopes {
		if active(scope) {
			continue
		}
		for _, job := range jobs {
			job.cancel()
		}
	}
}

// close starts nothing more, and stops the timers. The caller has cancelled
// the actor's context, so the work ends if it honours it.
func (w *Work[S, E, C]) close() {
	w.mu.Lock()
	w.closed = true
	timers := w.timers
	w.timers = map[uint64]Timer{}
	w.endLocked()
	w.mu.Unlock()
	for _, t := range timers {
		if t != nil { // nil: later will stop it once AfterFunc returns
			t.Stop()
		}
	}
}

func (w *Work[S, E, C]) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}
