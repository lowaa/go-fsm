package connsup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/lowaa/go-fsm"
	"github.com/lowaa/go-fsm/fsmactor"
)

// ErrRunTwice is returned by a second call to Run.
var ErrRunTwice = errors.New("connsup: Run called twice")

// Saving says what the supervisor does when the Store fails to save a move.
type Saving int

const (
	// RefuseTheMove makes a failed save fail the commit: the machine doesn't
	// move, and the actor holds the event, and every event behind it, and
	// retries them in order after CommitRetry. What is saved and what is live
	// never disagree, at the price that the supervisor stands still until the
	// Store recovers. It is the default.
	RefuseTheMove Saving = iota
	// SaveLater lets the machine move although the save failed: the
	// supervisor marks the status dirty, and rewrites it after CommitRetry,
	// doubling the wait up to Policy.BackoffCap while the Store stays down.
	// The supervisor keeps working, at the price that what is saved can lag
	// behind what is live.
	SaveLater
)

// Config is what a Supervisor needs. Only Addr and Dialer are required.
type Config struct {
	Addr   string
	Dialer Dialer
	// Clock defaults to SystemClock.
	Clock Clock
	// Store, if set, saves the status as it changes.
	Store Store
	// Saving is what a failed save does: RefuseTheMove by default.
	Saving Saving
	// Policy's zero fields take their DefaultPolicy values.
	Policy Policy
	// CommitRetry is how long to wait before saving again after the Store
	// failed: before retrying the refused events, or rewriting the dirty
	// status. The default is a second.
	CommitRetry time.Duration
	Logger      *slog.Logger
	// Processed, if set, is called by the actor after each event, once its
	// effects have been started. Tests use it to know where the actor is.
	Processed func(Step)
}

// Step reports one event the actor handled. Err is nil, or the Store's
// refusal (fsm.ErrCommit) that made the actor hold the event for a retry.
// Ignored is true when the machine dropped the event on purpose, as it does
// a stale outcome or a timer that was stopped.
type Step struct {
	Event   Event
	Err     error
	Ignored bool
}

func (c *Config) withDefaults() *Config {
	d := *c
	d.Policy = c.Policy.withDefaults()
	if d.Clock == nil {
		d.Clock = SystemClock{}
	}
	if d.CommitRetry == 0 {
		d.CommitRetry = time.Second
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &d
}

func (p Policy) withDefaults() Policy {
	d := DefaultPolicy
	set := func(dst *time.Duration, v time.Duration) {
		if v != 0 {
			*dst = v
		}
	}
	set(&d.ConnectTimeout, p.ConnectTimeout)
	set(&d.PingTimeout, p.PingTimeout)
	set(&d.Heartbeat, p.Heartbeat)
	set(&d.BackoffBase, p.BackoffBase)
	set(&d.BackoffCap, p.BackoffCap)
	if p.MaxAttempts != 0 {
		d.MaxAttempts = p.MaxAttempts
	}
	return d
}

type actor = fsmactor.Actor[State, Kind, Event, *Context, Effect]

// Supervisor keeps a connection up. The machine decides, and an fsmactor
// runs it: one goroutine, the only one that touches the machine, takes the
// events from a mailbox, and hands the effects to the runner.
type Supervisor struct {
	cfg    *Config
	actor  *actor
	runner *runner
	store  *saver

	// step is the event the actor is handling, as the machine's observer
	// and commit hook saw it, for Processed. Only the actor touches it, and
	// started, which says the machine's own start is over.
	step    Step
	started bool

	statusMu sync.Mutex
	status   Status

	// fatal is a failure no retry mends, which ends Run. Only the actor
	// writes it, before it stops the actor.
	fatal error

	lifeMu   sync.Mutex // guards ran and closed
	ran      bool
	closed   bool
	finished chan struct{} // closed when Run returns
}

// New makes a supervisor. Call Run to start it.
func New(cfg *Config) *Supervisor {
	if cfg.Dialer == nil {
		panic("connsup: Config.Dialer is required")
	}
	c := cfg.withDefaults()
	s := &Supervisor{
		cfg: c, runner: newRunner(c), status: Status{Phase: PhaseStopped},
		finished: make(chan struct{}),
	}
	s.store = &saver{cfg: c, report: s.refused}
	m := NewDefinition().New(NewContext(c.Policy), &fsm.Options[State, Event]{Observer: (*observer)(s)})
	m.OnCommit(s.store.commit)
	acfg := &fsmactor.Config[State, Kind, Event, *Context, Effect]{
		Machine: m, Start: Start{}, Runner: s.runner, Clock: c.Clock,
		OnError: s.onError, AfterEvent: s.afterEvent,
	}
	if c.Saving == RefuseTheMove {
		acfg.Retry = &fsmactor.RetryPolicy{After: c.CommitRetry}
	}
	s.actor = fsmactor.New(acfg)
	return s
}

// Start asks the supervisor to connect. It returns once the event is queued,
// and fails only once the supervisor has stopped: after Close, or once Run
// has ended.
func (s *Supervisor) Start() error { return s.post(Start{}) }

// Stop asks the supervisor to disconnect.
func (s *Supervisor) Stop() error { return s.post(Stop{}) }

func (s *Supervisor) post(ev Event) error { return s.actor.Post(context.Background(), ev) }

// Status is the latest status, as of the last event the actor handled.
func (s *Supervisor) Status() Status {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	return s.status
}

// Run is the supervisor's loop. It returns when ctx is done, after Close, or
// when the machine fails in a way that no retry mends. Either way everything
// it started has stopped by then, and every connection is closed.
func (s *Supervisor) Run(ctx context.Context) error {
	run, err := s.begin()
	if err != nil {
		return err
	}
	defer close(s.finished)
	if !run {
		return nil
	}
	err = s.actor.Run(ctx)
	// Run returns once the loop has; the work it tracked may still be
	// finishing, and may still be adding connections.
	<-s.actor.Done()
	s.runner.close()
	return s.outcome(ctx, err)
}

// begin claims the one Run, and reports whether it may start: not after
// Close. Close and begin share a lock, so either Close waits for this Run,
// or this Run starts nothing.
func (s *Supervisor) begin() (run bool, err error) {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.ran {
		return false, ErrRunTwice
	}
	s.ran = true
	return !s.closed, nil
}

// outcome is Run's error: the failure that ended it, if there was one;
// nothing after Close, even if Close interrupted the machine's start; and
// ctx.Err() itself when ctx ended it.
func (s *Supervisor) outcome(ctx context.Context, err error) error {
	s.lifeMu.Lock()
	closed := s.closed
	s.lifeMu.Unlock()
	switch {
	case s.fatal != nil:
		return s.fatal
	case closed || err == nil:
		return nil
	case ctx.Err() != nil && errors.Is(err, ctx.Err()):
		return ctx.Err()
	}
	return fmt.Errorf("connsup: %w", err)
}

// Close stops the supervisor and waits for Run to return, if Run has been
// called. Nothing it started is left: no goroutine, timer or connection. A Run
// that comes after Close starts nothing and returns nil at once.
func (s *Supervisor) Close() {
	s.lifeMu.Lock()
	s.closed = true
	ran := s.ran
	s.lifeMu.Unlock()
	// Background: Close waits for the dials and pings, which must honour
	// their contexts (ports.go).
	_ = s.actor.Close(context.Background())
	if ran {
		<-s.finished
	}
}

// onError is an event's failure that no retry mends: only a refused commit
// is expected, and that is held for the retry. Anything else means the
// definition is wrong, so it ends Run.
func (s *Supervisor) onError(ev Event, err error) {
	if s.fatal == nil {
		s.fatal = fmt.Errorf("connsup: fire %v: %w", ev.Kind(), err)
	}
	// Stop, not Close: this is the actor's own goroutine.
	s.actor.Stop()
}

// afterEvent publishes the status, reports the step, and, when saving later,
// schedules the rewrite of a status the Store failed to save.
func (s *Supervisor) afterEvent(_ context.Context, v fsm.View[State], c *Context, w *work) {
	st := statusOf(v.Configuration(), c)
	s.statusMu.Lock()
	s.status = st
	s.statusMu.Unlock()
	s.store.afterEvent(w)
	step := s.step
	s.step = Step{}
	if !s.started {
		// The machine's own start: no event the owner sent.
		s.started = true
		return
	}
	if s.cfg.Processed != nil {
		s.cfg.Processed(step)
	}
}

func (s *Supervisor) refused(ev Event, err error) {
	s.step = Step{Event: ev, Err: fmt.Errorf("%w: %w", fsm.ErrCommit, err)}
}

// observer records, for Processed, the event the machine handled.
type observer Supervisor

func (o *observer) Microstep(ev Event, _ []string, _, _ *fsm.Snapshot[State]) {
	o.step = Step{Event: ev}
}

func (o *observer) Dropped(ev Event, unhandled bool) {
	o.step = Step{Event: ev, Ignored: !unhandled}
}

func statusOf(leaves []State, c *Context) Status {
	st := Status{Failures: c.Failures}
	if len(leaves) > 0 {
		st.Phase = phaseOf[leaves[0]]
	}
	return st
}
