package connsup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/lowaa/go-fsm"
)

// ErrRunTwice is returned by a second call to Run.
var ErrRunTwice = errors.New("connsup: Run called twice")

const mailboxSize = 64

// Config is what a Supervisor needs. Only Addr and Dialer are required.
type Config struct {
	Addr   string
	Dialer Dialer
	// Clock defaults to SystemClock.
	Clock Clock
	// Store, if set, saves the status as it changes.
	Store Store
	// Policy's zero fields take their DefaultPolicy values.
	Policy Policy
	// CommitRetry is how long to wait before trying again an event whose
	// move the Store refused. The default is a second.
	CommitRetry time.Duration
	Logger      *slog.Logger
	// Processed, if set, is called by the actor after each event, once its
	// effects have been started. Tests use it to know where the actor is.
	Processed func(Step)
}

// Step reports one event the actor handled. Err is nil, or the Store's
// refusal (fsm.ErrCommit) that made the actor retry the event later. Held is
// true when the actor didn't fire the event at all, because an earlier one is
// waiting to be retried and this one must stay behind it.
type Step struct {
	Event Event
	Err   error
	Held  bool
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

// Supervisor keeps a connection up. It is an actor: Run is its goroutine,
// the only one that touches the machine, and everything else reaches it
// through its mailbox.
type Supervisor struct {
	cfg     *Config
	machine *Machine
	runner  *runner
	mailbox chan Event

	// saved is the last status the Store accepted. Only the actor reads it.
	saved *Status

	// held are the events waiting for a retry, in the order the machine must
	// see them: the refused ones, then those that arrived since. Only the
	// actor touches it. retrying says a retry is pending, and retryDue is
	// how its timer tells the actor that it is due.
	held     []Event
	retrying bool
	retryDue chan struct{}

	statusMu sync.Mutex
	status   Status

	lifeMu    sync.Mutex    // guards started and closed
	started   bool          // Run has been called
	closed    bool          // Close has been called
	finished  chan struct{} // closed when Run returns
	dead      chan struct{} // closed when the actor stops taking events
	quit      chan struct{} // closed by Close
	closeOnce sync.Once
}

// New makes a supervisor. Call Run to start it.
func New(cfg *Config) *Supervisor {
	if cfg.Dialer == nil {
		panic("connsup: Config.Dialer is required")
	}
	c := cfg.withDefaults()
	s := &Supervisor{
		cfg:      c,
		mailbox:  make(chan Event, mailboxSize),
		retryDue: make(chan struct{}, 1),
		status:   Status{Phase: PhaseStopped},
		finished: make(chan struct{}),
		dead:     make(chan struct{}),
		quit:     make(chan struct{}),
	}
	s.runner = newRunner(c, s.post, s.setStatus)
	s.machine = NewDefinition().New(NewContext(c.Policy), nil)
	s.machine.OnCommit(s.commit)
	return s
}

// Start asks the supervisor to connect. It returns once the event is queued.
func (s *Supervisor) Start() { s.post(Start{}) }

// Stop asks the supervisor to disconnect.
func (s *Supervisor) Stop() { s.post(Stop{}) }

// Status is the latest status the machine announced.
func (s *Supervisor) Status() Status {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	return s.status
}

func (s *Supervisor) setStatus(st Status) {
	s.statusMu.Lock()
	s.status = st
	s.statusMu.Unlock()
}

// post queues an event for the actor, and gives up once the actor is gone or
// Close was called, so no goroutine is left waiting for a mailbox nobody
// reads.
func (s *Supervisor) post(ev Event) {
	select {
	case s.mailbox <- ev:
	case <-s.dead:
	case <-s.quit:
	}
}

// Close stops the supervisor and waits for Run to return, if Run has been
// called. Nothing it started is left: no goroutine, timer or connection. A Run
// that comes after Close starts nothing and returns nil at once, so Close
// never has to wait for a Run that hasn't begun, and no Run can begin behind
// its back.
func (s *Supervisor) Close() {
	s.closeOnce.Do(func() { close(s.quit) })
	s.lifeMu.Lock()
	s.closed = true
	started := s.started
	s.lifeMu.Unlock()
	if started {
		<-s.finished
	}
}

// begin claims the one Run. It reports whether Run may go on to start the
// machine: not when Close came first. Close and begin share a lock, so one of
// them sees the other, and Close either waits for this Run or this Run starts
// nothing.
func (s *Supervisor) begin() (run bool, err error) {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.started {
		return false, ErrRunTwice
	}
	s.started = true
	return !s.closed, nil
}

// Run is the actor's loop. It returns when ctx is done, after Close, or when
// the machine fails in a way that no retry mends. Either way everything it
// started has stopped by then.
func (s *Supervisor) Run(ctx context.Context) error {
	run, err := s.begin()
	if err != nil {
		return err
	}
	defer close(s.finished)
	if !run {
		close(s.dead)
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		close(s.dead)
		cancel()
		s.runner.close()
	}()
	res, err := s.machine.Start(ctx, Start{})
	s.runner.run(ctx, res.Effects)
	if err != nil {
		return fmt.Errorf("connsup: start the machine: %w", err)
	}
	return s.loop(ctx)
}

func (s *Supervisor) loop(ctx context.Context) error {
	for {
		var err error
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.quit:
			return nil
		case <-s.retryDue:
			err = s.retry(ctx)
		case ev := <-s.mailbox:
			err = s.receive(ctx, ev)
		}
		if err != nil {
			return err
		}
	}
}

// receive takes an event from the mailbox. While a retry is pending it only
// queues the event behind the refused ones.
//
// Order matters because the events are the user's requests and the machine's
// answers to them, and the last request wins: a Stop that arrives after a
// refused Start must still be the last thing the machine sees. Fired first,
// it would be dropped in Stopped, and the retried Start would then leave the
// supervisor running although the user last asked it to stop. The same
// reordering loses a Start that follows a refused Stop.
func (s *Supervisor) receive(ctx context.Context, ev Event) error {
	if s.retrying {
		s.held = append(s.held, ev)
		s.report(Step{Event: ev, Held: true})
		return nil
	}
	return s.handle(ctx, ev)
}

// retry fires the held events in order. If the Store refuses one again, it and
// the rest wait for the next retry.
func (s *Supervisor) retry(ctx context.Context) error {
	s.retrying = false
	queue := s.held
	s.held = nil
	for i, ev := range queue {
		if s.retrying {
			s.held = append(s.held, queue[i:]...)
			return nil
		}
		if err := s.handle(ctx, ev); err != nil {
			return err
		}
	}
	return nil
}

// handle fires one event and starts its effects. They run even when Fire
// failed: those of the microsteps that completed stand. Only a refused commit
// is expected, and is retried; any other error means the definition is wrong.
func (s *Supervisor) handle(ctx context.Context, ev Event) error {
	res, err := s.machine.Fire(ctx, ev)
	s.runner.run(ctx, res.Effects)
	refused := errors.Is(err, fsm.ErrCommit)
	if refused {
		s.retryLater(res.Unprocessed)
	}
	s.report(Step{Event: ev, Err: refusal(err, refused)})
	if err != nil && !refused {
		return fmt.Errorf("connsup: fire %v: %w", ev.Kind(), err)
	}
	return nil
}

func refusal(err error, refused bool) error {
	if refused {
		return err
	}
	return nil
}

func (s *Supervisor) report(st Step) {
	if s.cfg.Processed != nil {
		s.cfg.Processed(st)
	}
}

// retryLater is the owner's side of a refused commit. The machine took no
// step, and handed back the events it didn't finish, so the owner decides:
// here, to hold them, and offer them again after a wait, through the Clock so
// that it is stopped on shutdown and tests don't wait. Events that arrive in
// the meantime queue behind them (see receive). A timer that went off stale by
// then is dropped by its guard, so a late retry does no harm.
func (s *Supervisor) retryLater(events []Event) {
	s.cfg.Logger.Warn("move refused; will retry", "events", len(events))
	s.held = slices.Concat(events, s.held)
	s.retrying = true
	s.runner.later(s.cfg.CommitRetry, func() {
		select {
		case s.retryDue <- struct{}{}:
		default: // a tick is already waiting
		}
	})
}

// commit saves the status before the move takes effect. It is the "refuse the
// move" policy: when the Store fails, the machine doesn't move, so what is
// saved and what is live never disagree, at the price that the supervisor
// stands still until the Store recovers. A policy of "carry on, save later"
// would instead return nil here and retry the save itself.
//
// It compares with the last saved status, not with c.Before: the owner may
// have changed the context between Fires.
func (s *Supervisor) commit(ctx context.Context, c *fsm.Commit[State, Event, *Context]) error {
	if s.cfg.Store == nil {
		return nil
	}
	st := statusOf(c.To, c.After)
	if s.saved != nil && *s.saved == st {
		return nil
	}
	if err := s.cfg.Store.Save(ctx, st); err != nil {
		return fmt.Errorf("save %v: %w", st, err)
	}
	s.saved = &st
	return nil
}

func statusOf(to *fsm.Snapshot[State], c *Context) Status {
	st := Status{Failures: c.Failures}
	if len(to.Leaves) > 0 {
		st.Phase = phaseOf[to.Leaves[0]]
	}
	return st
}
