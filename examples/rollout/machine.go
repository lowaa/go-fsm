package rollout

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/lowaa/go-statechart"
)

type (
	// Definition is the rollout's machine, ready to make instances from.
	Definition = statechart.Definition[State, Kind, Event, *Context, Effect]
	// Machine is one instance of the rollout's machine.
	Machine = statechart.Machine[State, Kind, Event, *Context, Effect]
	// Snapshot is a machine's configuration and history, as Restore takes it.
	Snapshot = statechart.Snapshot[State]

	spec       = statechart.Spec[State, Kind, Event, *Context, Effect]
	stateSpec  = statechart.StateSpec[State, Event, *Context, Effect]
	transition = statechart.TransitionSpec[State, Kind, Event, *Context, Effect]
	branchSpec = statechart.BranchSpec[State, Event, *Context, Effect]
	guardT     = statechart.Guard[State, Event, *Context]
	actionT    = statechart.Action[State, Event, *Context, Effect]
	out        = statechart.Out[State, Event, Effect]
)

var definition = sync.OnceValue(func() *Definition {
	def, err := statechart.Define(newSpec())
	if err != nil {
		// The spec is static, so this is a programming error, found by any test.
		panic("rollout: invalid definition: " + err.Error())
	}
	return def
})

// NewDefinition returns the rollout's machine definition. It panics if the
// definition is invalid, which only a change to this package can cause.
func NewDefinition() *Definition { return definition() }

// The machine decides and never does: creating the canary, shifting traffic
// and sampling metrics can fail and take time, so they are effects, and their
// outcomes come back as events this definition handles like any other.

func newSpec() *spec {
	return &spec{
		Root:        Root,
		States:      slicesOf(topStates(), progressingStates()),
		Transitions: slicesOf(lifecycle(), preparing(), traffic(), health(), approval(), unhandled()),
	}
}

func slicesOf[T any](groups ...[]T) []T {
	var all []T
	for _, g := range groups {
		all = append(all, g...)
	}
	return all
}

func topStates() []stateSpec {
	return []stateSpec{
		{ID: Root, Type: statechart.Composite, Initial: Idle},
		{ID: Idle, Parent: Root},
		// Paused and RollingBack sit beside Rollout, not in it: leaving
		// Rollout is what records its history, and what stops every timer
		// and cancels all the work inside it.
		{ID: Rollout, Parent: Root, Type: statechart.Composite, Initial: Preparing},
		{ID: Preparing, Parent: Rollout, Entry: []actionT{createCanary}},
		{ID: Progressing, Parent: Rollout, Type: statechart.Parallel},
		{ID: RolloutH, Parent: Rollout, Type: statechart.DeepHistory, Default: Preparing},
		{ID: Paused, Parent: Root},
		{ID: RollingBack, Parent: Root, Entry: []actionT{rollBack, dropPromoting(ErrRolledBack)}},
		{ID: Done, Parent: Root},
		{ID: Failed, Parent: Root},
	}
}

func progressingStates() []stateSpec {
	return []stateSpec{
		{ID: Traffic, Parent: Progressing, Type: statechart.Composite, Initial: Shifting},
		{ID: Shifting, Parent: Traffic, Entry: []actionT{setWeight}},
		{
			ID: Baking, Parent: Traffic,
			Entry: []actionT{startTimer(TimerBake, bake)},
			Exit:  []actionT{stopTimer(TimerBake)},
		},
		{ID: Advance, Parent: Traffic, Type: statechart.Choice, Branches: []branchSpec{
			// Guards that read the other regions see them as they were before
			// the microstep, which is when the bake ended.
			{Name: "health isn't healthy", When: notHealthy, To: Baking, Do: []actionT{wait("health is not healthy")}},
			{Name: "awaiting approval", When: awaitingApproval, To: Baking, Do: []actionT{wait("the step awaits approval")}},
			{Name: "last step", To: Done, When: lastStep, Do: []actionT{finish}},
			{Name: "next step", To: Shifting, Do: []actionT{nextStep}},
		}},
		{
			ID: Health, Parent: Progressing, Type: statechart.Composite, Initial: Healthy,
			Entry: []actionT{startTimer(TimerSample, sampleEvery)},
			Exit:  []actionT{stopTimer(TimerSample), forgetSample},
		},
		{ID: Judge, Parent: Health, Type: statechart.Choice, Branches: []branchSpec{
			// A choice's guards see the context from before the transition, so
			// Bad doesn't count this sample yet.
			{Name: "limit breached", When: breaches, To: Breached, Do: []actionT{recordBad}},
			{Name: "bad sample", When: badSample, To: Degraded, Do: []actionT{recordBad}},
			{Name: "recovered", When: wasBad, To: Healthy, Do: []actionT{recovered}},
			{Name: "good sample", To: Healthy, Do: []actionT{recordGood}},
		}},
		{ID: Healthy, Parent: Health},
		{ID: Degraded, Parent: Health},
		{ID: Breached, Parent: Health, Entry: []actionT{raiseAbort("health breached")}},
		{ID: Approval, Parent: Progressing, Type: statechart.Composite, Initial: Pending},
		{ID: Pending, Parent: Approval},
		{ID: Approved, Parent: Approval, Entry: []actionT{resetStaleApproval}},
	}
}

func lifecycle() []transition {
	return []transition{
		{From: Idle, On: KindStart, To: Rollout},
		{From: Rollout, On: KindPause, To: Paused},
		{From: Paused, On: KindResume, To: RolloutH},
		{From: Rollout, On: KindAbort, To: RollingBack},
		{From: Paused, On: KindAbort, To: RollingBack},
		// A restored machine ran no entry action, so nothing they start is
		// running. Re-entering through the history it records on the way out
		// lands exactly where it was, and starts it all again.
		{Name: "recover", From: Rollout, On: KindRecover, Type: statechart.Reenter, To: RolloutH},
		{Name: "recover", From: RollingBack, On: KindRecover, Type: statechart.Reenter},
		{From: RollingBack, On: KindRolledBack, To: Failed, Do: []actionT{rolledBack}},
	}
}

func preparing() []transition {
	return []transition{
		{From: Preparing, On: KindCanaryReady, When: canaryIsCurrent, To: Progressing, Do: []actionT{firstStep}},
		{From: Preparing, On: KindCanaryReady, Else: true, Type: statechart.Ignore},
		// A create that failed may have made part of a canary, so it rolls
		// back like any other failure, and the rollback deletes it.
		{From: Preparing, On: KindCanaryFailed, When: canaryFailureIsCurrent, Type: statechart.Internal, Do: []actionT{abortCreate}},
		{From: Preparing, On: KindCanaryFailed, Else: true, Type: statechart.Ignore},
	}
}

func traffic() []transition {
	return []transition{
		{From: Shifting, On: KindWeightSet, When: weightIsCurrent, To: Baking, Do: []actionT{weightSet}},
		{From: Shifting, On: KindWeightSet, Else: true, Type: statechart.Ignore},
		{From: Shifting, On: KindShiftFailed, When: shiftFailureIsCurrent, Type: statechart.Internal, Do: []actionT{abortShift}},
		{From: Shifting, On: KindShiftFailed, Else: true, Type: statechart.Ignore},
		{From: Baking, On: KindTimeout, When: timerIsCurrent(TimerBake), To: Advance},
		{From: Baking, On: KindTimeout, Else: true, Type: statechart.Ignore},
		{From: Baking, On: KindPromote, To: Advance},
		{Name: "restart bake", From: Baking, On: KindRestartBake, Type: statechart.Reenter},
		// Approve is Approval's business. Every region's leaf looks for a
		// transition, so without this the Root's refusal would answer it too,
		// from this region's leaf. Health and Approval do likewise.
		{From: Traffic, On: KindApprove, Type: statechart.Ignore},
	}
}

func health() []transition {
	return []transition{
		// From the region itself, so a local transition: Health isn't exited,
		// and its sample timer runs on.
		{From: Health, On: KindSampled, When: sampleIsCurrent, To: Judge, Do: []actionT{judged}},
		{From: Health, On: KindSampled, Else: true, Type: statechart.Ignore},
		{From: Breached, On: KindSampled, Type: statechart.Ignore},
		{Name: "sample", From: Health, On: KindTimeout, When: sampleDue(false), Type: statechart.Internal,
			Do: []actionT{sample, startTimer(TimerSample, sampleEvery)}},
		// A metrics source slower than the sampling would otherwise have every
		// sample go stale, and none judged: the canary would promote unchecked.
		// So the sample still awaited is judged bad, and its answer, if it
		// comes, is stale. The next tick asks again.
		{Name: "sample late", From: Health, On: KindTimeout, When: sampleDue(true), Type: statechart.Internal,
			Do: []actionT{sampleLate, startTimer(TimerSample, sampleEvery)}},
		{From: Health, On: KindTimeout, Else: true, Type: statechart.Ignore},
		{From: Health, On: KindPromote, Type: statechart.Ignore},
		{From: Health, On: KindApprove, Type: statechart.Ignore},
	}
}

func approval() []transition {
	return []transition{
		{From: Pending, On: KindApprove, When: approvesCurrent, To: Approved, Do: []actionT{noteApproval}},
		{From: Pending, On: KindApprove, Else: true, Type: statechart.Internal, Do: []actionT{refuseApproval(ErrNotCurrent)}},
		{From: Approved, On: KindApprove, When: approvesApproved, Type: statechart.Ignore},
		{From: Approved, On: KindApprove, When: approvesUnapproved, Type: statechart.Internal, Do: []actionT{noteApproval}},
		{From: Approved, On: KindApprove, Else: true, Type: statechart.Internal, Do: []actionT{refuseApproval(ErrNotCurrent)}},
		{From: Approved, On: KindStepStarted, To: Pending},
		{From: Approval, On: KindPromote, Type: statechart.Ignore},
	}
}

// unhandled is what the states above don't handle. Every kind is declared
// for every state, so an event the machine has no use for is dropped on
// purpose, and a missing handler shows up as an error in the exhaustive test.
func unhandled() []transition {
	ignore := func(k Kind) transition { return transition{From: Root, On: k, Type: statechart.Ignore} }
	return []transition{
		ignore(KindStart), ignore(KindPause), ignore(KindResume), ignore(KindAbort), ignore(KindRecover),
		ignore(KindCanaryReady), ignore(KindCanaryFailed), ignore(KindWeightSet), ignore(KindShiftFailed),
		ignore(KindSampled), ignore(KindRolledBack), ignore(KindTimeout), ignore(KindRestartBake),
		ignore(KindStepStarted),
		{From: Root, On: KindPromote, Type: statechart.Internal, Do: []actionT{refusePromote(ErrNotBaking)}},
		{From: Root, On: KindApprove, Type: statechart.Internal, Do: []actionT{refuseApproval(ErrNotProgressing)}},
	}
}

// guardOn narrows a guard to one event type. Any other event fails it.
func guardOn[E Event](name string, fn func(c *Context, ev E) bool) guardT {
	return guardT{Name: name, Fn: func(c *Context, ev Event, _ statechart.View[State]) bool {
		e, ok := ev.(E)
		return ok && fn(c, e)
	}}
}

func guard(name string, fn func(c *Context, v statechart.View[State]) bool) guardT {
	return guardT{Name: name, Fn: func(c *Context, _ Event, v statechart.View[State]) bool { return fn(c, v) }}
}

// isBad says whether a sample is bad: an error rate over the limit, or no
// sample at all, as a canary whose metrics can't be read can't be judged good.
// counts says whether an approval counts: it approves the current step, and
// was made while that step was current.
func (c *Context) counts(a Approve) bool { return a.Step == c.Step && a.At == a.Step }

func (c *Context) isBad(s Sampled) bool {
	return s.Err != nil || s.ErrorRate > c.Policy.MaxErrorRate
}

var (
	// An outcome is current when it belongs to the latest attempt, which only
	// grows, so an old one can never match again.
	canaryIsCurrent        = guardOn("attempt is current", func(c *Context, ev CanaryReady) bool { return ev.Attempt == c.Attempt })
	canaryFailureIsCurrent = guardOn("attempt is current", func(c *Context, ev CanaryFailed) bool { return ev.Attempt == c.Attempt })
	weightIsCurrent        = guardOn("attempt is current", func(c *Context, ev WeightSet) bool { return ev.Attempt == c.Attempt })
	shiftFailureIsCurrent  = guardOn("attempt is current", func(c *Context, ev ShiftFailed) bool { return ev.Attempt == c.Attempt })
	sampleIsCurrent        = guardOn("sample is current", func(c *Context, ev Sampled) bool {
		return ev.Seq == c.Sample && ev.Seq > c.Judged
	})
	approvesCurrent    = guardOn("step is current", func(c *Context, ev Approve) bool { return c.counts(ev) })
	approvesApproved   = guardOn("step is current, and approved", func(c *Context, ev Approve) bool { return c.counts(ev) && c.approved() })
	approvesUnapproved = guardOn("step is current, not approved", func(c *Context, ev Approve) bool { return c.counts(ev) && !c.approved() })

	breaches = guardOn("bad, and the limit's reached", func(c *Context, ev Sampled) bool {
		return c.isBad(ev) && c.Bad+1 >= c.Policy.BreachAfter
	})
	badSample = guardOn("bad", func(c *Context, ev Sampled) bool { return c.isBad(ev) })
	wasBad    = guard("the last was bad", func(c *Context, _ statechart.View[State]) bool { return c.Bad > 0 })

	notHealthy = guard("Health not Healthy", func(_ *Context, v statechart.View[State]) bool { return !v.Is(Healthy) })
	// awaitingApproval asks the context, not the region: Approved can be
	// left over from the step before, when the store refused the row of its
	// reset and a restart came before the retry.
	awaitingApproval = guard("gated, not approved", func(c *Context, _ statechart.View[State]) bool {
		return c.gated() && !c.approved()
	})
	lastStep = guard("no step after it", func(c *Context, _ statechart.View[State]) bool { return c.lastStep() })
)

// sampleDue is the sample timer going off, with a sample still awaited or
// not.
func sampleDue(awaited bool) guardT {
	name := "sample timer is current, none awaited"
	if awaited {
		name = "sample timer is current, one awaited"
	}
	return guardOn(name, func(c *Context, ev Timeout) bool {
		return ev.Timer == TimerSample && c.Timers.Current(TimerSample, ev.Gen) && (c.Sample > c.Judged) == awaited
	})
}

func timerIsCurrent(name TimerName) guardT {
	return guardOn(string(name)+" timer is current", func(c *Context, ev Timeout) bool {
		return ev.Timer == name && c.Timers.Current(name, ev.Gen)
	})
}

func action(name string, fn func(c *Context, ev Event, o out)) actionT {
	return actionT{Name: name, Fn: func(_ context.Context, c *Context, ev Event, o out) { fn(c, ev, o) }}
}

func bake(c *Context) time.Duration        { return c.Policy.Bake }
func sampleEvery(c *Context) time.Duration { return c.Policy.SampleEvery }

func startTimer(name TimerName, after func(*Context) time.Duration) actionT {
	return action("start "+string(name)+" timer", func(c *Context, _ Event, o out) {
		o.Emit(StartTimer{Name: name, After: after(c), Gen: c.Timers.Arm(name)})
	})
}

// stopTimer asks for the timer to be stopped, and disarms its generation,
// which makes its Timeout stale if it went off before the stop.
func stopTimer(name TimerName) actionT {
	return action("stop "+string(name)+" timer", func(c *Context, _ Event, o out) {
		c.Timers.Disarm(name)
		o.Emit(StopTimer{Name: name})
	})
}

var (
	createCanary = action("create canary", func(c *Context, _ Event, o out) {
		c.Attempt++
		o.Emit(CreateCanary{Attempt: c.Attempt})
	})
	firstStep = action("first step", func(c *Context, _ Event, o out) {
		c.Step = 1
		o.Note(fmt.Sprintf("canary ready: step 1 of %d at %d%%", len(c.Plan.Steps), c.weightOf(1)))
	})
	// setWeight sends a breached canary no more traffic. A Fire never ends in
	// Breached, as it raises Abort, but a row saved as the store refused the
	// Abort's does, and Recover re-enters both: it rolls back without a shift.
	// An entry action sees the configuration being entered, so it knows.
	setWeight = action("set weight", func(c *Context, _ Event, o out) {
		if !o.Is(Breached) {
			c.Attempt++
			o.Emit(SetWeight{Attempt: c.Attempt, Weight: c.weightOf(c.Step)})
		}
	})
	// weightSet answers a Promote waiting for this step: the reply goes on the
	// transition that knows the weight is set.
	weightSet = action("weight set", func(c *Context, ev Event, o out) {
		c.Weight = ev.(WeightSet).Weight
		o.Note(fmt.Sprintf("step %d at %d%%: baking", c.Step, c.Weight))
		if c.Promoting != 0 {
			o.Emit(Reply{Call: c.Promoting, Value: c.Weight})
			c.Promoting = 0
		}
	})
	abortShift = action("abort", func(_ *Context, ev Event, o out) {
		o.Raise(Abort{Reason: fmt.Sprintf("shift failed: %v", ev.(ShiftFailed).Err)})
	})
	nextStep = action("next step", func(c *Context, ev Event, o out) {
		c.Step++
		o.Note(fmt.Sprintf("%s: step %d at %d%%", promotedBy(ev), c.Step, c.weightOf(c.Step)))
		o.Raise(StepStarted{Step: c.Step})
		if p, ok := ev.(Promote); ok {
			c.Promoting = p.Call
			//lint:ignore S1016 an event and an effect that share fields by chance: a conversion would tie them
			o.Emit(Defer{Call: p.Call})
		}
	})
	finish = action("finish", func(c *Context, ev Event, o out) {
		o.Note(fmt.Sprintf("%s: rolled out at %d%%", promotedBy(ev), c.Weight))
		if p, ok := ev.(Promote); ok {
			o.Emit(Reply{Call: p.Call, Value: c.Weight})
		}
	})
	rollBack = action("roll back", func(c *Context, ev Event, o out) {
		if a, ok := ev.(Abort); ok {
			o.Note("rolling back: " + a.Reason)
		}
		o.Emit(RollBack{Shifted: c.Step > 0})
	})
	rolledBack = action("rolled back", func(c *Context, ev Event, o out) {
		if err := ev.(RolledBack).Err; err != nil {
			o.Note(fmt.Sprintf("rollback failed: %v", err))
			return
		}
		c.Weight = 0
		o.Note("rolled back")
	})
	abortCreate = action("abort", func(_ *Context, ev Event, o out) {
		o.Raise(Abort{Reason: fmt.Sprintf("canary failed: %v", ev.(CanaryFailed).Err)})
	})
	noteApproval = action("note approval", func(c *Context, ev Event, o out) {
		if !c.approved() {
			c.Approvals = append(c.Approvals, c.Step)
		}
		o.Note(fmt.Sprintf("step %d approved by %s", c.Step, ev.(Approve).By))
	})
	// resetStaleApproval puts the region right when Recover or Resume
	// re-enters an Approved left over from the step before. Entered by an
	// Approve, the step is approved by then.
	resetStaleApproval = action("reset stale approval", func(c *Context, _ Event, o out) {
		if !c.approved() {
			o.Raise(StepStarted{Step: c.Step})
		}
	})
	sample = action("sample", func(c *Context, _ Event, o out) {
		c.Sample++
		o.Emit(Sample{Seq: c.Sample})
	})
	sampleLate = action("sample late", func(c *Context, _ Event, o out) {
		o.Raise(Sampled{Seq: c.Sample, Err: ErrSampleLate})
	})
	// forgetSample drops the sample leaving Health cancelled, so it isn't
	// awaited when Health is entered again.
	forgetSample = action("forget sample", func(c *Context, _ Event, _ out) { c.Judged = c.Sample })
	judged       = action("judged", func(c *Context, ev Event, _ out) { c.Judged = ev.(Sampled).Seq })
	recordBad    = action("record bad sample", func(c *Context, ev Event, o out) {
		c.Bad++
		o.Note(fmt.Sprintf("%s: %d bad in a row", describe(c, ev.(Sampled)), c.Bad))
	})
	recovered = action("recovered", func(c *Context, ev Event, o out) {
		c.Bad = 0
		o.Note(describe(c, ev.(Sampled)) + ": recovered, the bake starts over")
		o.Raise(RestartBake{})
	})
	recordGood = action("record good sample", func(c *Context, ev Event, o out) {
		o.Note(describe(c, ev.(Sampled)))
	})
)

func describe(c *Context, s Sampled) string {
	if s.Err != nil {
		return fmt.Sprintf("no sample: %v", s.Err)
	}
	return fmt.Sprintf("error rate %.2f%% (limit %.2f%%)", 100*s.ErrorRate, 100*c.Policy.MaxErrorRate)
}

func promotedBy(ev Event) string {
	if _, ok := ev.(Promote); ok {
		return "promoted"
	}
	return "baked"
}

func raiseAbort(reason string) actionT {
	return action("raise abort", func(_ *Context, _ Event, o out) { o.Raise(Abort{Reason: reason}) })
}

// wait is a branch back to Baking, which re-enters it: the bake starts over,
// to check again once it ends. A Promote that came this way is told why not.
func wait(why string) actionT {
	return action("wait", func(c *Context, ev Event, o out) {
		o.Note(fmt.Sprintf("step %d waits: %s", c.Step, why))
		if p, ok := ev.(Promote); ok {
			o.Emit(Reply{Call: p.Call, Err: fmt.Errorf("%w: %s", ErrNotPromoted, why)})
		}
	})
}

// refusePromote answers a Promote with err.
func refusePromote(err error) actionT {
	return action("refuse promote", func(_ *Context, ev Event, o out) {
		if p, ok := ev.(Promote); ok {
			o.Emit(Reply{Call: p.Call, Err: err})
		}
	})
}

// dropPromoting answers the Promote waiting for its step's weight with err.
func dropPromoting(err error) actionT {
	return action("drop promote", func(c *Context, _ Event, o out) {
		if c.Promoting != 0 {
			o.Emit(Reply{Call: c.Promoting, Err: err})
			c.Promoting = 0
		}
	})
}

func refuseApproval(err error) actionT {
	return action("refuse approval", func(c *Context, ev Event, o out) {
		a := ev.(Approve)
		o.Emit(Reply{Call: a.Call, Err: fmt.Errorf("%w: approved step %d, made at step %d, at step %d", err, a.Step, a.At, c.Step)})
	})
}
