package rollout

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/lowaa/go-statechart"
	"github.com/lowaa/go-statechart/chartactor"
)

// State identifies a state of the machine. The zero value is unused:
// go-statechart reads a zero ID as "none".
type State int

// The states. Rollout holds the work of one rollout, and Progressing its three
// regions: Traffic, Health and Approval.
const (
	Root State = iota + 1
	Idle
	Rollout
	Preparing
	Progressing
	Traffic
	Shifting
	Baking
	Advance // a choice: the next step, Done, or back to Baking to wait
	Health
	Judge // a choice: Healthy, Degraded or Breached
	Healthy
	Degraded
	Breached
	Approval
	Pending
	Approved
	RolloutH // Rollout's deep history, which Resume and Recover go back through
	Paused
	RollingBack
	Done
	Failed
)

var stateNames = [...]string{
	Root: "Root", Idle: "Idle", Rollout: "Rollout", Preparing: "Preparing",
	Progressing: "Progressing", Traffic: "Traffic", Shifting: "Shifting", Baking: "Baking",
	Advance: "Advance", Health: "Health", Judge: "Judge", Healthy: "Healthy",
	Degraded: "Degraded", Breached: "Breached", Approval: "Approval", Pending: "Pending",
	Approved: "Approved", RolloutH: "RolloutH", Paused: "Paused", RollingBack: "RollingBack",
	Done: "Done", Failed: "Failed",
}

func (s State) String() string {
	if s <= 0 || int(s) >= len(stateNames) {
		return fmt.Sprintf("State(%d)", int(s))
	}
	return stateNames[s]
}

// MarshalText saves a state by its name, not its number: a version that adds
// states renumbers them, and an audit row must still read the same.
func (s State) MarshalText() ([]byte, error) {
	if s <= 0 || int(s) >= len(stateNames) {
		return nil, fmt.Errorf("rollout: no state %d", int(s))
	}
	return []byte(stateNames[s]), nil
}

// UnmarshalText reads a state saved by MarshalText.
func (s *State) UnmarshalText(b []byte) error {
	i := slices.Index(stateNames[:], string(b))
	if i <= 0 {
		return fmt.Errorf("rollout: no state %q", b)
	}
	*s = State(i)
	return nil
}

// Kind is an event's kind, which transitions match on.
type Kind int

// The event kinds.
const (
	KindStart Kind = iota + 1
	KindPause
	KindResume
	KindAbort
	KindRecover
	KindPromote
	KindApprove
	KindCanaryReady
	KindCanaryFailed
	KindWeightSet
	KindShiftFailed
	KindSampled
	KindRolledBack
	KindTimeout
	KindRestartBake
	KindStepStarted
)

var kindNames = [...]string{
	KindStart: "Start", KindPause: "Pause", KindResume: "Resume", KindAbort: "Abort",
	KindRecover: "Recover", KindPromote: "Promote", KindApprove: "Approve",
	KindCanaryReady: "CanaryReady", KindCanaryFailed: "CanaryFailed", KindWeightSet: "WeightSet",
	KindShiftFailed: "ShiftFailed", KindSampled: "Sampled", KindRolledBack: "RolledBack",
	KindTimeout: "Timeout", KindRestartBake: "RestartBake", KindStepStarted: "StepStarted",
}

func (k Kind) String() string {
	if k <= 0 || int(k) >= len(kindNames) {
		return fmt.Sprintf("Kind(%d)", int(k))
	}
	return kindNames[k]
}

// TimerName names one of the machine's timers. At most one of each is armed.
type TimerName string

// The timers.
const (
	TimerBake   TimerName = "bake"
	TimerSample TimerName = "sample"
)

// Event is anything the machine reacts to.
type Event interface{ Kind() Kind }

// Start begins the rollout.
type Start struct{}

// Pause stops the rollout where it is, until Resume.
type Pause struct{}

// Resume goes back to where Pause left the rollout.
type Resume struct{}

// Abort rolls the rollout back. A person posts it, and the machine raises it
// when the health checks breach their limit or a shift fails.
type Abort struct{ Reason string }

// Recover restarts the work of a machine restored from the audit log: the
// restore runs no entry action, so nothing they started is running.
type Recover struct{}

// Promote ends the current step's bake now, as if its timer had gone off.
type Promote struct{ Call chartactor.CallID }

// Approve approves Step, so it may promote. By is who approved it, and At
// the step that was current when they did. An approval counts only for the
// step current when it was made: so one refused as too early stays refused,
// however late it is replayed.
type Approve struct {
	Call chartactor.CallID
	Step int
	At   int
	By   string
}

// The outcomes of the cluster's work carry the Attempt that asked for them.
// A pause and resume asks again, and the cancelled attempt can still answer
// after it: its outcome is then stale.

// CanaryReady reports that create Attempt made the canary.
type CanaryReady struct{ Attempt int }

// CanaryFailed reports that create Attempt couldn't make the canary.
type CanaryFailed struct {
	Attempt int
	Err     error
}

// WeightSet reports that shift Attempt set the traffic weight to Weight.
type WeightSet struct{ Attempt, Weight int }

// ShiftFailed reports that shift Attempt couldn't set the traffic weight.
type ShiftFailed struct {
	Attempt int
	Err     error
}

// Sampled is metrics sample Seq: the canary's error rate, or the error that
// kept the sample from being taken.
type Sampled struct {
	Seq       int
	ErrorRate float64
	Err       error
}

// RolledBack reports that the rollback is over: the weight is 0 and the
// canary deleted, unless Err says otherwise.
type RolledBack struct{ Err error }

// Timeout reports that a timer went off. Gen says which arming of it: a timer
// that went off just as it was stopped is already in the mailbox, and its Gen
// is then out of date.
type Timeout struct {
	Timer TimerName
	Gen   int
}

// RestartBake restarts the bake. Health raises it when the canary recovers,
// so a step promotes only after a whole bake of good health.
type RestartBake struct{}

// StepStarted is raised by Traffic when it moves to a new step, so Approval,
// which Traffic can't move itself, starts over for it.
type StepStarted struct{ Step int }

// Kind implements Event.
func (Start) Kind() Kind { return KindStart }

// Kind implements Event.
func (Pause) Kind() Kind { return KindPause }

// Kind implements Event.
func (Resume) Kind() Kind { return KindResume }

// Kind implements Event.
func (Abort) Kind() Kind { return KindAbort }

// Kind implements Event.
func (Recover) Kind() Kind { return KindRecover }

// Kind implements Event.
func (Promote) Kind() Kind { return KindPromote }

// Kind implements Event.
func (Approve) Kind() Kind { return KindApprove }

// Kind implements Event.
func (CanaryReady) Kind() Kind { return KindCanaryReady }

// Kind implements Event.
func (CanaryFailed) Kind() Kind { return KindCanaryFailed }

// Kind implements Event.
func (WeightSet) Kind() Kind { return KindWeightSet }

// Kind implements Event.
func (ShiftFailed) Kind() Kind { return KindShiftFailed }

// Kind implements Event.
func (Sampled) Kind() Kind { return KindSampled }

// Kind implements Event.
func (RolledBack) Kind() Kind { return KindRolledBack }

// Kind implements Event.
func (Timeout) Kind() Kind { return KindTimeout }

// Kind implements Event.
func (RestartBake) Kind() Kind { return KindRestartBake }

// Kind implements Event.
func (StepStarted) Kind() Kind { return KindStepStarted }

// Effect is work the machine asks its owner to do.
type Effect interface{ effect() }

// CreateCanary asks for the canary to be created. Its outcome is a
// CanaryReady or CanaryFailed. It is Preparing's work: leaving Preparing
// cancels it.
type CreateCanary struct{ Attempt int }

// SetWeight asks for Weight percent of the traffic to go to the canary. Its
// outcome is a WeightSet or ShiftFailed. It is Shifting's work: leaving
// Shifting cancels it.
type SetWeight struct{ Attempt, Weight int }

// Sample asks the metrics source for sample Seq. Its outcome is a Sampled.
// It is Health's work: leaving Health cancels it.
type Sample struct{ Seq int }

// RollBack asks for the weight to be set to 0 and the canary deleted, once
// the create and shift work cancelled on the way has returned. Shifted says
// whether any shift was ever asked for: before one, no traffic was sent, and
// there is no weight to reset. Its outcome is a RolledBack.
type RollBack struct{ Shifted bool }

// StartTimer asks for a Timeout{Name, Gen} after After, replacing any timer
// of that name still running.
type StartTimer struct {
	Name  TimerName
	After time.Duration
	Gen   int
}

// StopTimer asks for the timer Name to be stopped. It may already have gone
// off, so the state that armed it also disarms its generation, which makes a
// Timeout that comes anyway stale, and ignored.
type StopTimer struct{ Name TimerName }

// Reply answers a call: the actor routes it to its caller, and the runner
// never sees it.
type Reply struct {
	Call  chartactor.CallID
	Value any
	Err   error
}

// Defer holds a call's answer back for a Reply from a later microstep.
type Defer struct{ Call chartactor.CallID }

// Reply implements chartactor.Replier.
func (r Reply) Reply() (chartactor.CallID, any, error) { return r.Call, r.Value, r.Err }

// Defer implements chartactor.Deferrer.
func (d Defer) Defer() chartactor.CallID { return d.Call }

func (CreateCanary) effect() {}
func (SetWeight) effect()    {}
func (Sample) effect()       {}
func (RollBack) effect()     {}
func (StartTimer) effect()   {}
func (StopTimer) effect()    {}
func (Reply) effect()        {}
func (Defer) effect()        {}

// The errors a call can be answered with.
var (
	// ErrNotBaking answers a Promote while no step is baking.
	ErrNotBaking = errors.New("rollout: no step is baking")
	// ErrNotPromoted answers a Promote the Advance choice turned down. It is
	// wrapped with the reason.
	ErrNotPromoted = errors.New("rollout: not promoted")
	// ErrRolledBack answers a Promote whose step was rolled back before its
	// weight was set.
	ErrRolledBack = errors.New("rollout: rolled back")
	// ErrNotCurrent answers an Approve for a step other than the current one.
	ErrNotCurrent = errors.New("rollout: not the current step")
	// ErrSampleLate is the error of a sample that didn't come before the
	// next was due, which counts as bad.
	ErrSampleLate = errors.New("rollout: no sample within the sampling period")
	// ErrNotProgressing answers an Approve while no step is in progress.
	ErrNotProgressing = errors.New("rollout: no step in progress")
)

// Plan is what to roll out: the traffic weights of the steps, in order, and
// the steps, numbered from 1, that need an approval before they promote.
type Plan struct {
	Steps []int
	Gated []int
}

// Validate reports whether the plan can be rolled out: weights that rise,
// from above 0 to 100, and gates on steps that exist.
func (p *Plan) Validate() error {
	if len(p.Steps) == 0 {
		return errors.New("rollout: a plan needs steps")
	}
	prev := 0
	for i, w := range p.Steps {
		if w <= prev || w > 100 {
			return fmt.Errorf("rollout: step %d's weight %d doesn't rise from %d up to 100", i+1, w, prev)
		}
		prev = w
	}
	if prev != 100 {
		return fmt.Errorf("rollout: the last step's weight is %d, not 100", prev)
	}
	for _, g := range p.Gated {
		if g < 1 || g > len(p.Steps) {
			return fmt.Errorf("rollout: gate on step %d, of %d", g, len(p.Steps))
		}
	}
	return nil
}

// Policy is how the steps are judged. It lives in the machine's context
// because guards and actions can only see the context.
type Policy struct {
	// Bake is how long a step runs before it may promote.
	Bake time.Duration
	// SampleEvery is how often the canary's metrics are sampled.
	SampleEvery time.Duration
	// MaxErrorRate is the highest error rate of a good sample.
	MaxErrorRate float64
	// BreachAfter is how many bad samples in a row breach the limit.
	BreachAfter int
}

// DefaultPolicy is what a zero field of a Config's Policy becomes.
var DefaultPolicy = Policy{
	Bake:         10 * time.Minute,
	SampleEvery:  time.Minute,
	MaxErrorRate: 0.01,
	BreachAfter:  3,
}

// Context is the machine's data. It is plain values, so Clone is deep and it
// saves as JSON, and anything with a lifetime (work, timers, calls in
// flight) stays out in the runner and the actor.
type Context struct {
	Plan   Plan
	Policy Policy
	// Step is the current step, from 1; 0 before the first.
	Step int
	// Weight is the canary's share of the traffic, as last confirmed.
	Weight int
	// Bad is how many bad samples in a row there have been.
	Bad int
	// Approvals is the steps approved. The Approval region says whether the
	// current step is, but a step and its reset are two microsteps, and two
	// rows: a restart between them would find Approved at a step nobody
	// approved. This is saved in the same row as the step.
	Approvals []int
	// Attempt is the latest create or shift asked for, never reset: an
	// outcome for any other is stale.
	Attempt int
	// Sample is the latest sample asked for, and Judged the latest judged,
	// neither ever reset: a Sampled is current only if it is the latest asked
	// for, and only once.
	Sample, Judged int
	// Promoting is the Promote waiting for its step's weight to be set.
	Promoting chartactor.CallID
	// Timers says which generation of each timer is armed.
	Timers statechart.Generations[TimerName]
}

// NewContext is the context of a rollout that hasn't started.
func NewContext(plan *Plan, p *Policy) *Context {
	return &Context{Plan: plan.clone(), Policy: *p}
}

// Clone returns a deep copy.
func (c *Context) Clone() *Context {
	d := *c
	d.Plan = c.Plan.clone()
	d.Approvals = slices.Clone(c.Approvals)
	d.Timers = c.Timers.Clone()
	return &d
}

func (p Plan) clone() Plan {
	return Plan{Steps: slices.Clone(p.Steps), Gated: slices.Clone(p.Gated)}
}

// weightOf is step's weight, from 1.
func (c *Context) weightOf(step int) int { return c.Plan.Steps[step-1] }

func (c *Context) lastStep() bool { return c.Step == len(c.Plan.Steps) }

func (c *Context) gated() bool { return slices.Contains(c.Plan.Gated, c.Step) }

func (c *Context) approved() bool { return slices.Contains(c.Approvals, c.Step) }

// Phase is what an observer needs to know of the rollout's progress.
type Phase int

// The phases.
const (
	PhaseIdle Phase = iota + 1
	PhasePreparing
	PhaseShifting
	PhaseBaking
	PhasePaused
	PhaseRollingBack
	PhaseDone
	PhaseFailed
)

var phaseNames = [...]string{
	PhaseIdle: "idle", PhasePreparing: "preparing", PhaseShifting: "shifting", PhaseBaking: "baking",
	PhasePaused: "paused", PhaseRollingBack: "rolling back", PhaseDone: "done", PhaseFailed: "failed",
}

func (p Phase) String() string {
	if p <= 0 || int(p) >= len(phaseNames) {
		return fmt.Sprintf("Phase(%d)", int(p))
	}
	return phaseNames[p]
}

// Status is the controller's observable state. Health is the Health region's
// state, and Approved whether the current step is approved, both only while
// a step is in progress. It is comparable, so "has it changed" is ==.
type Status struct {
	Phase    Phase
	Step     int
	Weight   int
	Health   State
	Approved bool
}

func (s Status) String() string {
	out := fmt.Sprintf("%v, step %d at %d%%", s.Phase, s.Step, s.Weight)
	if s.Health != 0 {
		out += ", " + s.Health.String()
	}
	if s.Approved {
		out += ", approved"
	}
	return out
}

var phaseOf = map[State]Phase{
	Idle: PhaseIdle, Preparing: PhasePreparing, Shifting: PhaseShifting, Baking: PhaseBaking,
	Paused: PhasePaused, RollingBack: PhaseRollingBack, Done: PhaseDone, Failed: PhaseFailed,
}

// statusOf reads the status from the configuration and the context, so the
// machine emits nothing for it.
func statusOf(v statechart.View[State], c *Context) Status {
	st := Status{Step: c.Step, Weight: c.Weight}
	for leaf, phase := range phaseOf {
		if v.Is(leaf) {
			st.Phase = phase
		}
	}
	for _, h := range []State{Healthy, Degraded, Breached} {
		if v.Is(h) {
			st.Health = h
		}
	}
	st.Approved = v.Is(Progressing) && c.approved()
	return st
}
