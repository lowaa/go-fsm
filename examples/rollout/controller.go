package rollout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/lowaa/go-statechart"
	"github.com/lowaa/go-statechart/chartactor"
)

// Config is what a Controller needs. Plan, Cluster, Metrics and Audit are
// required.
type Config struct {
	Plan    Plan
	Cluster Cluster
	Metrics Metrics
	Audit   AuditStore
	// Policy's zero fields take their DefaultPolicy values.
	Policy Policy
	// Clock defaults to SystemClock.
	Clock Clock
	// Retry is how a move the audit store refused is retried: by default
	// after a second, doubling while the store stays down, up to 30 seconds.
	Retry *chartactor.RetryPolicy
	// From, if set, is the audit row to restart from, such as the store's
	// last. The controller then carries on where that row left the rollout,
	// and Plan and Policy come from the row.
	From *Row
	// Approvals are the approvals the caller stored, which a restart from
	// From replays, after Recover. Replaying any is safe: each carries the
	// step that was current when it was made, and counts only for that step,
	// so one that was refused, or has gone through, changes nothing.
	Approvals []StoredApproval
	// Observer, if set, is told of every microstep beside the controller's
	// own observer, such as a chartslog.Observer.
	Observer statechart.Observer[State, Event]
	Logger   *slog.Logger
	// Processed, if set, is called by the actor after each event, once its
	// effects have been started. Tests use it to know where the actor is.
	Processed func(Report)
}

// StoredApproval is an approval of Step, by By, as the caller stores it. At
// is the step that was current when it was made: NewApproval sets it.
type StoredApproval struct {
	Step int
	At   int
	By   string
}

// DefaultRetry is the Retry a Config without one gets.
var DefaultRetry = chartactor.RetryPolicy{After: time.Second, Factor: 2, Max: 30 * time.Second}

// Report is one event the actor handled. Start is set, and Event nil, for
// the machine's own start, or for a restored machine, the actor finding it
// started: it comes first, before any event. Err is nil, or the audit
// store's refusal (statechart.ErrCommit) that made the actor hold the event for a
// retry. Ignored is true when the machine dropped the event on purpose, as it
// does a stale outcome, and moved nowhere. Work is how many pieces of work
// the event started, each of which reports back with an event of its own
// unless it's cancelled.
type Report struct {
	Start   bool
	Event   Event
	Err     error
	Ignored bool
	Work    int
}

func (c *Config) withDefaults() *Config {
	d := *c
	d.Policy = c.Policy.withDefaults()
	if d.Clock == nil {
		d.Clock = SystemClock{}
	}
	if d.Retry == nil {
		r := DefaultRetry
		d.Retry = &r
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &d
}

func (p Policy) withDefaults() Policy {
	d := DefaultPolicy
	if p.Bake != 0 {
		d.Bake = p.Bake
	}
	if p.SampleEvery != 0 {
		d.SampleEvery = p.SampleEvery
	}
	if p.MaxErrorRate != 0 {
		d.MaxErrorRate = p.MaxErrorRate
	}
	if p.BreachAfter != 0 {
		d.BreachAfter = p.BreachAfter
	}
	return d
}

type actor = chartactor.Actor[State, Kind, Event, *Context, Effect]

// Controller runs one rollout. The machine decides, and a chartactor runs it:
// one goroutine, the only one that touches the machine, takes the events from
// a mailbox and hands the effects to the runner.
type Controller struct {
	cfg    *Config
	actor  *actor
	runner *runner

	// dropped and moved say, for Processed, whether the machine dropped an
	// event on purpose and whether a microstep committed while it handled
	// the event in hand, as its observer saw. An event that moved the
	// machine can still raise one that is dropped, so the two are kept
	// apart. Only the actor touches them.
	dropped, moved bool

	statusMu sync.Mutex
	status   Status

	// fatal is a failure no retry mends, which ends Run. Only the actor
	// writes it, before it stops the actor.
	fatal error
}

// New makes a controller, for a new rollout or, with Config.From, one
// restarted from its audit log. Call Run to start it.
func New(cfg *Config) (*Controller, error) {
	if cfg.Cluster == nil || cfg.Metrics == nil || cfg.Audit == nil {
		return nil, errors.New("rollout: Config needs a Cluster, Metrics and an Audit store")
	}
	c := cfg.withDefaults()
	ctl := &Controller{cfg: c, runner: newRunner(c)}
	m, err := ctl.machine()
	if err != nil {
		return nil, err
	}
	audit := &auditor{store: c.Audit, log: c.Logger}
	m.OnCommit(audit.commit)
	ctl.status = Status{Phase: PhaseIdle}
	if c.From != nil {
		ctl.status = statusOf(m, m.Context())
	}
	ctl.actor = chartactor.New(&chartactor.Config[State, Kind, Event, *Context, Effect]{
		Machine: m, Runner: ctl.runner, Clock: c.Clock, Retry: c.Retry,
		OnError: ctl.onError, AfterEvent: ctl.afterEvent,
	})
	if c.From != nil {
		// Queued before Run, so Recover is the restored machine's first event,
		// and the approvals follow it. Post fails only once the actor is
		// closed, or its mailbox full, and this one is new, and unbounded.
		_ = ctl.post(Recover{})
		for _, a := range c.Approvals {
			_ = ctl.post(Approve{Step: a.Step, At: a.At, By: a.By})
		}
	}
	return ctl, nil
}

func (ctl *Controller) machine() (*Machine, error) {
	opts := &statechart.Options[State, Event]{Observer: statechart.Observers((*observer)(ctl), ctl.cfg.Observer)}
	def := NewDefinition()
	if ctl.cfg.From != nil {
		return restore(def, ctl.cfg.From, opts)
	}
	if err := ctl.cfg.Plan.Validate(); err != nil {
		return nil, err
	}
	return def.New(NewContext(&ctl.cfg.Plan, &ctl.cfg.Policy), opts), nil
}

// Start begins the rollout. It returns once the event is queued, and fails
// only once the controller has stopped. Pause, Resume and Abort do likewise.
func (ctl *Controller) Start() error { return ctl.post(Start{}) }

// Pause stops the rollout where it is: its timers stop, and the work in
// flight is cancelled.
func (ctl *Controller) Pause() error { return ctl.post(Pause{}) }

// Resume goes back to exactly where Pause left the rollout. The bake starts
// over.
func (ctl *Controller) Resume() error { return ctl.post(Resume{}) }

// Abort rolls the rollout back.
func (ctl *Controller) Abort(reason string) error { return ctl.post(Abort{Reason: reason}) }

func (ctl *Controller) post(ev Event) error { return ctl.actor.Post(context.Background(), ev) }

// Promote ends the current step's bake now. It returns the weight of the
// step it promoted to, once that weight is set, or for the last step, the
// weight it finished at. A step that may not promote yet is ErrNotPromoted,
// with the reason; the bake then starts over, as it does when its timer ends
// with the step still waiting. A Promote waiting for its shift isn't
// answered while the rollout is paused, only once the shift is done after
// Resume, or rolled back. ctx bounds the wait: given up before the actor
// began the Promote, it is withdrawn; after, the promotion goes ahead, and
// only the answer is lost.
func (ctl *Controller) Promote(ctx context.Context) (int, error) {
	return chartactor.CallAs[int](ctx, ctl.actor, func(id chartactor.CallID) Event { return Promote{Call: id} })
}

// NewApproval makes an approval of step, by by, made now: at the step the
// status says is current. The caller stores it, then sends it with Approve.
// The status is as of the last event the actor handled, so it can lag: an
// approval made just as the step changes may be stamped with the step before,
// and refused. That is the safe way to be wrong; the person approves again.
func (ctl *Controller) NewApproval(step int, by string) StoredApproval {
	return StoredApproval{Step: step, At: ctl.Status().Step, By: by}
}

// Approve sends an approval NewApproval made, so its step may promote. The
// caller stores the approval before it calls, and passes what it stored as
// Config.Approvals to a restart, which replays it. That replay is what makes
// the call safe to mark durable: its caller giving up doesn't withdraw it,
// and one that Close drops is replayed. An approval of a step other than the
// current one, or made while another was, is ErrNotCurrent, then and on
// every replay.
func (ctl *Controller) Approve(ctx context.Context, a StoredApproval) error {
	_, err := ctl.actor.Call(ctx, func(id chartactor.CallID) Event {
		return Approve{Call: id, Step: a.Step, At: a.At, By: a.By}
	}, chartactor.Durable())
	return err
}

// Status is the latest status, as of the last event the actor handled.
func (ctl *Controller) Status() Status {
	ctl.statusMu.Lock()
	defer ctl.statusMu.Unlock()
	return ctl.status
}

// Run is the controller's loop. It returns when ctx is done, after Close, or
// when the machine fails in a way that no retry mends. Work it started may
// still be finishing, a rollback above all, which is owed: Close is what
// waits for it, within a bound.
func (ctl *Controller) Run(ctx context.Context) error {
	err := ctl.actor.Run(ctx)
	// fatal was written on the actor's goroutine, which is Run's own.
	if ctl.fatal != nil {
		return ctl.fatal
	}
	return err
}

// Close stops the controller, and waits for the work it started until ctx is
// done. A rollback already under way is owed, so it carries on, under a
// context that ends with ctx: a cluster that never answers can't hold Close
// for longer. Its error is chartactor's ErrCloseTimeout when ctx ran out.
func (ctl *Controller) Close(ctx context.Context) error {
	return ctl.actor.Close(ctx)
}

// onError is an event's failure that no retry mends: only a refused commit
// is expected, and that is held for the retry. Anything else means the
// definition is wrong, so it ends Run.
func (ctl *Controller) onError(ev Event, err error) {
	if ctl.fatal == nil {
		ctl.fatal = fmt.Errorf("rollout: fire %v: %w", ev.Kind(), err)
	}
	// Stop, not Close: this is the actor's own goroutine.
	ctl.actor.Stop()
}

// afterEvent publishes the status and reports the step.
func (ctl *Controller) afterEvent(_ context.Context, h *handled) {
	st := statusOf(h.View, h.Ctx)
	ctl.statusMu.Lock()
	ctl.status = st
	ctl.statusMu.Unlock()
	ignored := ctl.dropped && !ctl.moved
	ctl.dropped, ctl.moved = false, false
	started := ctl.runner.takeStarted()
	if ctl.cfg.Processed == nil {
		return
	}
	r := Report{Start: h.Start, Ignored: ignored, Work: started}
	if !h.Start {
		r.Event = h.Event
	}
	if h.Held {
		r.Err = h.Err
	}
	ctl.cfg.Processed(r)
}

// observer records, for Processed, whether the machine ignored the event.
type observer Controller

func (o *observer) Microstep(*statechart.Microstep[State, Event]) { o.moved = true }

func (o *observer) Dropped(d *statechart.Drop[State, Event]) {
	if !d.Unhandled {
		o.dropped = true
	}
}
