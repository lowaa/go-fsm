package rollout

import (
	"context"

	"github.com/lowaa/go-statechart/chartactor"
)

type (
	work    = chartactor.Work[State, Event, *Context]
	step    = chartactor.Step[State, Event, *Context]
	handled = chartactor.Handled[State, Event, *Context]
)

// runner does what the machine asks for, as the actor's chartactor.Runner.
// The cluster and the metrics can fail and take time, so their calls run as
// the actor's tracked work and report back as events: the only way the
// outside reaches the machine.
//
// Each is scoped to the state that wants it, so leaving Preparing cancels the
// create, leaving Shifting the shift, and leaving Health a sample. The
// machine has no cancel effects to emit.
type runner struct {
	cluster Cluster
	metrics Metrics

	// timers are the timers running, by name, and started the work begun
	// for the event in hand. Only Run and the controller's AfterEvent touch
	// them, on the actor's goroutine, so they need no lock.
	timers  map[TimerName]*chartactor.Pending
	started int
}

func newRunner(cfg *Config) *runner {
	return &runner{cluster: cfg.Cluster, metrics: cfg.Metrics, timers: map[TimerName]*chartactor.Pending{}}
}

// Run starts one effect, on the actor's goroutine, and returns without
// waiting for any outcome, so the actor goes on handling events.
func (r *runner) Run(_ context.Context, f Effect, s *step) {
	w := s.Work
	switch f := f.(type) {
	case CreateCanary:
		r.started++
		w.GoScoped(Preparing, func(ctx context.Context) (Event, bool) { return r.create(ctx, f) })
	case SetWeight:
		r.started++
		w.GoScoped(Shifting, func(ctx context.Context) (Event, bool) { return r.shift(ctx, f) })
	case Sample:
		r.started++
		w.GoScoped(Health, func(ctx context.Context) (Event, bool) { return r.sample(ctx, f) })
	case RollBack:
		r.started++
		r.rollBack(w, f)
	case StartTimer:
		// The machine stops a timer before arming it again, but for the
		// sample timer, which re-arms itself as it goes off; this keeps one
		// timer per name either way.
		r.stopTimer(f.Name)
		r.timers[f.Name] = w.After(f.After, Timeout{Timer: f.Name, Gen: f.Gen})
	case StopTimer:
		r.stopTimer(f.Name)
	}
}

func (r *runner) stopTimer(name TimerName) {
	if p, ok := r.timers[name]; ok {
		p.Stop()
		delete(r.timers, name)
	}
}

// takeStarted is how many pieces of work the event in hand started, each of
// which reports back with one event unless it is cancelled first.
func (r *runner) takeStarted() int {
	n := r.started
	r.started = 0
	return n
}

// A failure of work the machine cancelled is stale by definition, so it
// isn't worth an event. A success is reported anyway: the machine knows
// whether it still wants it.

func (r *runner) create(ctx context.Context, f CreateCanary) (Event, bool) {
	if err := r.cluster.CreateCanary(ctx); err != nil {
		return CanaryFailed{Attempt: f.Attempt, Err: err}, ctx.Err() == nil
	}
	//lint:ignore S1016 an effect and its outcome that share fields by chance: a conversion would tie them
	return CanaryReady{Attempt: f.Attempt}, true
}

func (r *runner) shift(ctx context.Context, f SetWeight) (Event, bool) {
	if err := r.cluster.SetWeight(ctx, f.Weight); err != nil {
		return ShiftFailed{Attempt: f.Attempt, Err: err}, ctx.Err() == nil
	}
	//lint:ignore S1016 an effect and its outcome that share fields by chance: a conversion would tie them
	return WeightSet{Attempt: f.Attempt, Weight: f.Weight}, true
}

func (r *runner) sample(ctx context.Context, f Sample) (Event, bool) {
	rate, err := r.metrics.ErrorRate(ctx)
	if err != nil && ctx.Err() != nil {
		return nil, false
	}
	return Sampled{Seq: f.Seq, ErrorRate: rate, Err: err}, true
}

// rollBack sets the weight to 0 and deletes the canary, but only once the
// create and shift work that leaving Rollout cancelled has returned: a shift
// still finishing could otherwise set its weight after the rollback's, or
// send traffic to a canary that's gone. Deleting the canary with traffic
// still on it would fail requests, so a failed shift to 0 keeps it. Before
// any shift there is no traffic on it, nor a weight to reset: a canary that
// was only part made, which a shift might fail against, is just deleted.
func (r *runner) rollBack(w *work, f RollBack) {
	w.AfterScope([]State{Preparing, Shifting}, func(ctx context.Context) (Event, bool) {
		if f.Shifted {
			if err := r.cluster.SetWeight(ctx, 0); err != nil {
				return RolledBack{Err: err}, true
			}
		}
		return RolledBack{Err: r.cluster.DeleteCanary(ctx)}, true
	})
}
