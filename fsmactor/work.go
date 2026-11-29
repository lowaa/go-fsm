package fsmactor

import (
	"context"
	"slices"
	"sync"
	"time"
)

// Runner gets each effect, in order, on the actor's goroutine. ctx is the
// actor's, cancelled at Close, for a quick effect that does I/O. Slow work
// goes through w, so the actor tracks it. Run may Post to the actor, but
// must not Call or Inspect it, which would wait for the goroutine Run is on.
type Runner[State comparable, Event, Effect any] interface {
	Run(ctx context.Context, f Effect, w *Work[State, Event])
}

// Work is how a Runner starts slow work. Every goroutine it starts is
// tracked: Close cancels it, and Done waits for it. After Close it starts
// nothing. It is safe for concurrent use.
type Work[State comparable, Event any] struct {
	post  func(Event)
	clock Clock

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
}

// scopedJob is one piece of GoScoped work: done is closed once it has
// returned, for AfterScope to wait on.
type scopedJob struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func newWork[State comparable, Event any](clock Clock, post func(Event)) *Work[State, Event] {
	return &Work[State, Event]{
		post: post, clock: clock, done: make(chan struct{}),
		scopes: map[State][]*scopedJob{}, timers: map[uint64]Timer{},
	}
}

// Go runs fn on a goroutine the actor tracks, under the actor's context. The
// event it returns, if ok, is posted to the actor, and dropped after Close.
func (w *Work[S, E]) Go(fn func(ctx context.Context) (ev E, ok bool)) {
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
func (w *Work[S, E]) GoScoped(scope S, fn func(ctx context.Context) (ev E, ok bool)) {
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

// AfterScope runs fn, tracked like Go and under the actor's context, once
// every piece of work GoScoped started for scope before this call has
// returned: cleanup that must not race that work, such as removing a
// worktree a cancelled `git worktree add` may still be making. With none
// running, it starts at once. Once registered, fn runs even if the actor is
// closed while it waits, as the cleanup it does is still owed; its ctx is
// then done, and its event dropped.
func (w *Work[S, E]) AfterScope(scope S, fn func(ctx context.Context) (ev E, ok bool)) {
	w.mu.Lock()
	ctx, ok := w.enterLocked()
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
// stopped at Close. Pair it with fsm.Generations, so a timer that fires
// after the machine has moved on is recognised as stale.
func (w *Work[S, E]) After(d time.Duration, ev E) {
	w.later(d, func() { w.post(ev) })
}

// later calls f after d, as a tracked timer.
func (w *Work[S, E]) later(d time.Duration, f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.lastKey++
	key := w.lastKey
	w.timers[key] = w.clock.AfterFunc(d, func() {
		if !w.fire(key) {
			return
		}
		defer w.exit()
		f()
	})
}

// fire counts a timer's call as running, unless Close came first. A Stop can
// lose the race against the call, so stopping a timer alone doesn't mean its
// call is over: Done waits for the calls that began.
func (w *Work[S, E]) fire(key uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.timers, key)
	_, ok := w.enterLocked()
	return ok
}

func (w *Work[S, E]) run(ctx context.Context, fn func(context.Context) (E, bool), after func()) {
	defer w.exit()
	if after != nil {
		// The outcome is posted before the job counts as returned, so an
		// AfterScope's event always follows the work's.
		defer after()
	}
	if ev, ok := fn(ctx); ok {
		w.post(ev)
	}
}

// start gives the work the actor's context, and counts the loop as running.
func (w *Work[S, E]) start(ctx context.Context) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ctx = ctx
	w.running++
}

func (w *Work[S, E]) enterLocked() (context.Context, bool) {
	if w.closed || w.ctx == nil {
		return nil, false
	}
	w.running++
	return w.ctx, true
}

func (w *Work[S, E]) exit() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running--
	w.endLocked()
}

func (w *Work[S, E]) endLocked() {
	if w.closed && w.running == 0 && !w.ended {
		w.ended = true
		close(w.done)
	}
}

func (w *Work[S, E]) unscope(scope S, job *scopedJob) {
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
func (w *Work[S, E]) cancelExited(active func(S) bool) {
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
func (w *Work[S, E]) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	for key, t := range w.timers {
		t.Stop()
		delete(w.timers, key)
	}
	w.endLocked()
}

func (w *Work[S, E]) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}
