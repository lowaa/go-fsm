// Package chartactor runs a statechart.Machine as an actor. The machine stays pure:
// it decides and returns effects. The actor owns everything around it: the
// goroutine and the mailbox, callers that want an answer, the work effects
// start and its outcomes, and shutting down. docs/chartactor.md is the design.
package chartactor

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/lowaa/go-statechart"
)

// Config is what an Actor needs. Only Machine is required.
type Config[State, Kind comparable, Event statechart.HasKind[Kind], Ctx statechart.Cloner[Ctx], Effect any] struct {
	// Machine is New'd or Restored, with its hooks set. Run starts it if it
	// hasn't started.
	Machine *statechart.Machine[State, Kind, Event, Ctx, Effect]
	// Start is the event Start is given, when Run starts the machine. The
	// zero Event will do, as Start never asks its kind.
	Start Event
	// Runner gets the effects that aren't replies or deferrals. With none,
	// they are dropped.
	Runner Runner[State, Event, Ctx, Effect]
	// Clock is for timers and retries: the real one by default.
	Clock Clock
	// Mailbox bounds the events queued by Post, Call and Inspect, which fail
	// with ErrMailboxFull when it's reached. 0, the default, is unbounded.
	Mailbox int
	// Retry, if set, holds a refused commit's events, and every event behind
	// them, and retries them in order. When nil, a refused commit is its
	// call's reply, or OnError's for a Post.
	Retry *RetryPolicy
	// OnError gets a Post'ed event's error, which no caller is waiting for,
	// on the actor's goroutine. The actor's own events, such as work
	// outcomes, count as Post'ed. It is called once, with the event that was
	// Post'ed, even when the error is that of an event raised by it: the
	// events the error left unhandled are AfterEvent's, in
	// Handled.Unprocessed.
	OnError func(ev Event, err error)
	// Abandoned makes the event the machine is told a deferred call's caller
	// gave up with, so it can unwind; false posts nothing. It runs on the
	// actor's goroutine.
	Abandoned func(id CallID) (Event, bool)
	// AfterEvent runs on the actor after each event: once the Runner has had
	// its effects and scoped work of states exited has been cancelled, and
	// before any reply, so a caller that reads what it
	// published sees its own event. It is for the owner to publish a status
	// others read without queuing, to log the event's outcome, and to
	// schedule its own work through h.Work, such as a Later. It must not
	// keep h or h.View, or keep or change h.Ctx. It may Post to the actor,
	// but must not Call or Inspect it, which would wait for its own
	// goroutine. It doesn't run after a Later, which isn't an event: a Later
	// that changes what AfterEvent publishes publishes it itself.
	AfterEvent func(ctx context.Context, h *Handled[State, Event, Ctx])
}

// Step is what the Runner is given with each of an event's effects: the
// event, and the machine and its context as the event's Fire left them,
// after its last microstep that committed, raised events' included. The
// Runner is given the same Step for each of the event's effects. It must
// not keep the Step or View, or keep or change Ctx. View and Ctx are the
// live machine and context, for the actor's goroutine only: work started
// through Work copies what it needs from them rather than capturing them.
type Step[State comparable, Event, Ctx any] struct {
	Event Event
	// Start is set for the machine's own start: when Run started the
	// machine, and so for Start's effects. AfterEvent's is set too when Run
	// found the machine started already, as a restored machine is, and
	// nothing was fired. Event is then Config.Start.
	Start bool
	View  statechart.View[State]
	Ctx   Ctx
	Work  *Work[State, Event, Ctx]
}

// Handled is what AfterEvent is given: the event the actor handled, and the
// machine as it is now, as the Runner was given them, and how it went.
type Handled[State comparable, Event, Ctx any] struct {
	Step[State, Event, Ctx]
	// Err is the Fire's error, or Start's. Unless Held, it is also the
	// call's reply, or OnError's for a Post, with one exception: a commit
	// refused as Close began can't be held, so its call is answered
	// ErrDropped, and a Post's error goes nowhere.
	Err error
	// Held is set when Err is a refused commit and Config.Retry holds the
	// event to try again, so the error isn't final.
	Held bool
	// Unprocessed is the events that Err left unhandled, in order: the one
	// that failed, which is Event itself or one raised by it, then every
	// raised event queued behind it. The actor drops them, so this is the
	// owner's chance to log them or Post them again. It is empty when Held,
	// as the actor then retries them itself.
	Unprocessed []Event
}

// RetryPolicy is how a refused commit is retried.
type RetryPolicy struct {
	// After is the wait before the first retry, on the actor's clock, and
	// again once an event has gone through. Below 0 means 0.
	After time.Duration
	// Factor multiplies the wait for each further refusal in a row, so a
	// store that stays down is tried less and less often. Below 1, the zero
	// value included, the wait stays fixed at After.
	Factor float64
	// Max caps every wait, the first included; 0 is no cap.
	Max time.Duration
}

// Actor runs one machine. Its goroutine, Run's, is the only one that touches
// the machine, its context and its results.
type Actor[State, Kind comparable, Event statechart.HasKind[Kind], Ctx statechart.Cloner[Ctx], Effect any] struct {
	cfg     Config[State, Kind, Event, Ctx, Effect]
	m       *statechart.Machine[State, Kind, Event, Ctx, Effect]
	mailbox *mailbox[Event]
	calls   *calls
	work    *Work[State, Event, Ctx]
	// refusals counts the refused commits in a row, for the retry's
	// backoff: 0 once an event goes through. Only the actor's goroutine
	// touches it.
	refusals int

	mu      sync.Mutex // guards started, closed and cancel
	started bool
	closed  bool
	cancel  context.CancelFunc
}

// New makes an actor. Call Run to start it.
func New[State, Kind comparable, Event statechart.HasKind[Kind], Ctx statechart.Cloner[Ctx], Effect any](cfg *Config[State, Kind, Event, Ctx, Effect]) *Actor[State, Kind, Event, Ctx, Effect] {
	if cfg.Machine == nil {
		panic("chartactor: Config.Machine is required")
	}
	a := &Actor[State, Kind, Event, Ctx, Effect]{cfg: *cfg, m: cfg.Machine, mailbox: newMailbox[Event](cfg.Mailbox)}
	if a.cfg.Clock == nil {
		a.cfg.Clock = realClock{}
	}
	var abandon func(CallID)
	if cfg.Abandoned != nil {
		abandon = func(id CallID) { a.postOwn(&envelope[Event]{abandoned: id, durable: true}) }
	}
	a.calls = newCalls(abandon)
	a.work = newWork(a.cfg.Clock, func(ev Event) { a.postOwn(own(ev)) }, a.between)
	return a
}

// between queues fn to run on the actor's goroutine, between events: a
// Later's.
func (a *Actor[S, K, E, C, F]) between(fn func(context.Context, statechart.View[S], C)) {
	a.postOwn(&envelope[E]{durable: true, inspect: func(ctx context.Context) { fn(ctx, a.m, a.m.Context()) }})
}

// postOwn queues an event of the actor's own, which after Close is dropped.
func (a *Actor[S, K, E, C, F]) postOwn(env *envelope[E]) {
	_ = a.mailbox.put(env, false) // only ErrClosed: the actor is gone
}

// Run is the actor's loop. It returns when ctx is done (with ctx.Err()) or
// Stop or Close is called (with nil), and the actor is closed either way. It returns
// an error, and closes the actor, if the machine can't be started. A Run
// after Close starts nothing, and returns nil at once.
func (a *Actor[S, K, E, C, F]) Run(ctx context.Context) error {
	actx, err := a.begin(ctx)
	if actx == nil {
		return err
	}
	defer a.work.exit()
	defer a.shutdown()
	if err := a.start(actx); err != nil {
		return err
	}
	a.loop(actx)
	return ctx.Err()
}

// begin claims the one Run, and makes the actor's context. Close and begin
// share a lock, so either this Run sees the Close, or the Close cancels this
// Run's context.
func (a *Actor[S, K, E, C, F]) begin(ctx context.Context) (context.Context, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.started {
		return nil, errRunTwice
	}
	a.started = true
	if a.closed {
		return nil, nil
	}
	actx, cancel := context.WithCancel(ctx) // #nosec G118 -- kept in a.cancel, which shutdown calls on every way out of Run
	a.cancel = cancel
	a.work.start(actx)
	return actx, nil
}

// start starts the machine, unless it already has, and handles the result
// as an event's. Only an error that left it unstarted ends Run: one from a
// raised event is OnError's, as for a Post.
func (a *Actor[S, K, E, C, F]) start(ctx context.Context) error {
	res, err := a.m.Start(ctx, a.cfg.Start)
	if errors.Is(err, statechart.ErrStarted) {
		a.afterEvent(ctx, &Handled[S, E, C]{Step: *a.step(a.cfg.Start, true)})
		return nil
	}
	if err != nil && len(res.Unprocessed) == 0 {
		return fmt.Errorf("chartactor: start the machine: %w", err)
	}
	a.settle(ctx, own(a.cfg.Start), res, err, true)
	return nil
}

func (a *Actor[S, K, E, C, F]) loop(ctx context.Context) {
	for ctx.Err() == nil {
		if env := a.mailbox.take(); env != nil {
			a.handle(ctx, env)
			continue
		}
		select {
		case <-a.mailbox.ready:
		case <-ctx.Done():
		}
	}
}

// handle deals with one envelope. If something of the owner's panics on the
// way, such as an action, the Runner or an Inspect's function, and the owner
// recovers around Run, the loop is gone and nothing else would ever answer
// the envelope in hand, as it is no longer in the mailbox: so it is dropped.
func (a *Actor[S, K, E, C, F]) handle(ctx context.Context, env *envelope[E]) {
	handled := false
	defer func() {
		if !handled {
			a.drop(env)
		}
	}()
	switch {
	case !env.begin():
		// Withdrawn: its caller has been told, or there is none.
	case env.inspect != nil:
		a.runBetween(ctx, env)
	case env.abandoned != 0:
		if ev, ok := a.cfg.Abandoned(env.abandoned); ok {
			a.fire(ctx, own(ev))
		}
	default:
		a.fire(ctx, env)
	}
	handled = true
}

func (a *Actor[S, K, E, C, F]) fire(ctx context.Context, env *envelope[E]) {
	res, err := a.m.Fire(ctx, env.ev)
	a.settle(ctx, env, res, err, false)
}

// runBetween runs an Inspect's or a Later's function. One taken as Close
// began is dropped instead, so a Later never begins once the loop has seen
// Close cancel the actor's context.
func (a *Actor[S, K, E, C, F]) runBetween(ctx context.Context, env *envelope[E]) {
	if ctx.Err() != nil {
		a.drop(env)
		return
	}
	env.inspect(ctx)
	// A Later may have started scoped work for a state that isn't active.
	a.work.cancelExited(a.m.Is)
	if env.inspected != nil {
		env.inspected <- nil
	}
}

// settle does everything after the machine has handled env, in the design's
// order: decide the replies and note the deferrals, run the other effects,
// cancel the scoped work of states that were exited, hold a refused commit's
// events, run AfterEvent, then answer: the decided replies, and the call's
// default reply. AfterEvent comes before every answer, so a caller that reads
// what it published after its Call sees its own event.
func (a *Actor[S, K, E, C, F]) settle(ctx context.Context, env *envelope[E], res *statechart.Result[E, F], err error, start bool) {
	// The replies are decided as the effects are routed, before anything
	// runs, so nothing after can answer or drop their calls; they are
	// delivered once the rest is done, so no caller sees one before the
	// effects that precede it have gone to the Runner, or before AfterEvent.
	// The deferred delivery is for a panic with the owner recovering, in an
	// effect's Reply or Defer, the Runner or AfterEvent: a decided reply
	// still reaches its caller. So it's set up before routing, which adds to
	// replies as it claims each one.
	var replies []*claimed
	delivered := false
	deliver := func() {
		if !delivered {
			delivered = true
			for _, r := range replies {
				r.deliver()
			}
		}
	}
	defer deliver()
	rest := a.route(res.Effects, &replies)
	a.run(ctx, rest, a.step(env.ev, start))
	a.work.cancelExited(a.m.Is)
	answered, retrying := a.hold(env, res, err)
	if !retrying {
		a.refusals = 0 // the next outage starts from Retry.After
	}
	// A Step of its own, as the Runner was told not to keep or change its.
	h := &Handled[S, E, C]{Step: *a.step(env.ev, start), Err: err, Held: retrying}
	if !retrying {
		h.Unprocessed = res.Unprocessed
	}
	a.afterEvent(ctx, h)
	deliver()
	if !answered {
		a.answer(env, err)
	}
}

// route claims the replies, adding each to replies as it does, and notes
// the deferrals, in the order they came. It returns the effects for the
// Runner.
func (a *Actor[S, K, E, C, F]) route(effects []F, replies *[]*claimed) (rest []F) {
	for _, f := range effects {
		switch v := any(f).(type) {
		case Replier:
			id, value, err := v.Reply()
			if r := a.calls.claim(id, value, err); r != nil {
				*replies = append(*replies, r)
			}
		case Deferrer:
			a.calls.deferral(v.Defer())
		default:
			rest = append(rest, f)
		}
	}
	return rest
}

// step is the event and the machine as it is now, for the Runner and
// AfterEvent.
func (a *Actor[S, K, E, C, F]) step(ev E, start bool) *Step[S, E, C] {
	return &Step[S, E, C]{Event: ev, Start: start, View: a.m, Ctx: a.m.Context(), Work: a.work}
}

// run hands the effects to the Runner, in order.
func (a *Actor[S, K, E, C, F]) run(ctx context.Context, effects []F, s *Step[S, E, C]) {
	if a.cfg.Runner == nil {
		return
	}
	for _, f := range effects {
		a.cfg.Runner.Run(ctx, f, s)
	}
}

// hold is the retry after a refused commit. It reports whether it answered
// the event, which then gets its reply when it finally runs, and whether it
// is retrying it. The call goes with
// the first event held, the one whose microstep was refused: events raised
// before it had committed, and theirs stand.
func (a *Actor[S, K, E, C, F]) hold(env *envelope[E], res *statechart.Result[E, F], err error) (answered, retrying bool) {
	if a.cfg.Retry == nil || !errors.Is(err, statechart.ErrCommit) || len(res.Unprocessed) == 0 {
		return false, false
	}
	held := make([]*envelope[E], len(res.Unprocessed))
	for i, ev := range res.Unprocessed {
		held[i] = own(ev)
	}
	held[0].call = env.call
	if !a.mailbox.hold(held) {
		// Closed while it ran: nothing more will be taken.
		a.calls.answer(env.call, nil, ErrDropped)
		return true, false
	}
	a.work.later(a.nextRetryWait(), a.mailbox.release)
	return true, true
}

// nextRetryWait is the wait before this retry: After times Factor to the
// power of the refusals in a row before it, capped at Max. It is worked out
// from the count, not from the last wait, so a tiny After can't round down to
// a wait that never grows.
func (a *Actor[S, K, E, C, F]) nextRetryWait() time.Duration {
	p := a.cfg.Retry
	wait := float64(max(p.After, 0))
	if p.Factor > 1 {
		wait *= math.Pow(p.Factor, float64(a.refusals))
	}
	a.refusals++
	// A float too large for a Duration converts to an arbitrary value, and
	// float64(MaxInt64) rounds up to 2^63, itself too large: hence the
	// strict test.
	d := time.Duration(math.MaxInt64)
	if wait < math.MaxInt64 {
		d = time.Duration(wait)
	}
	if p.Max > 0 {
		d = min(d, p.Max)
	}
	return d
}

// answer gives env's call its default reply, or for a Post its error to
// OnError.
func (a *Actor[S, K, E, C, F]) answer(env *envelope[E], err error) {
	switch {
	case env.call != 0:
		a.calls.settle(env.call, err)
	case err != nil && a.cfg.OnError != nil:
		a.cfg.OnError(env.ev, err)
	}
}

// afterEvent runs AfterEvent, then checks the scopes again: AfterEvent may
// have started scoped work for a state that isn't active.
func (a *Actor[S, K, E, C, F]) afterEvent(ctx context.Context, h *Handled[S, E, C]) {
	if a.cfg.AfterEvent != nil {
		a.cfg.AfterEvent(ctx, h)
		a.work.cancelExited(a.m.Is)
	}
}

// Stop begins shutting the actor down, as Close does, and returns at once,
// without waiting for anything. It is the way to shut down from inside: from
// the Runner, AfterEvent, a Later, the commit hook or tracked work, where
// Close would wait for the goroutine it is called on. Done says when it's
// over. It is safe to call more than once, from any goroutine, and before
// Run.
func (a *Actor[S, K, E, C, F]) Stop() { a.shutdown() }

// Close is Stop, then a wait: no more events, queued ones and open calls
// answered ErrDropped, tracked work and timers cancelled. The event being
// handled, if any, finishes, and its call gets its reply. Close waits for
// every goroutine the actor started until ctx is done, then returns
// ErrCloseTimeout with how many are still running. It is safe to call more
// than once, from any goroutine, and before Run. Called from the actor's own
// goroutine, or from work it tracks, it can't see that goroutine return, so
// it waits for all of ctx: use Stop there.
func (a *Actor[S, K, E, C, F]) Close(ctx context.Context) error {
	a.Stop()
	// Cleanup still owed runs on within ctx's bound, and no longer: Close
	// waits only here, so ending it when ctx is done, below, is the bound.
	select {
	case <-a.work.done:
		return nil
	default:
	}
	select {
	case <-a.work.done:
		return nil
	case <-ctx.Done():
		a.work.cleanupOver()
		return fmt.Errorf("%w: %d goroutines still running: %w", ErrCloseTimeout, a.work.count(), ctx.Err())
	}
}

// Done is closed when every goroutine the actor started has returned, the
// loop included: after a Close that timed out, the owner waits on it before
// closing what the work uses. It is never closed before Close, or before the
// end of Run.
func (a *Actor[S, K, E, C, F]) Done() <-chan struct{} { return a.work.done }

func (a *Actor[S, K, E, C, F]) shutdown() {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	cancel := a.cancel
	a.mu.Unlock()
	for _, env := range a.mailbox.close() {
		a.drop(env)
	}
	a.calls.close()
	if cancel != nil {
		cancel()
	}
	a.work.close()
}

// drop answers an envelope that won't be handled to its end: one Close took
// from the mailbox, or one whose handling panicked. A call already answered
// keeps its answer. A Post has no one waiting, and isn't given to OnError,
// which runs only on the actor.
func (a *Actor[S, K, E, C, F]) drop(env *envelope[E]) {
	switch {
	case env.call != 0:
		a.calls.answer(env.call, nil, ErrDropped)
	case env.inspected != nil:
		env.inspected <- ErrDropped
	}
}
