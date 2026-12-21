package rollout

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
	"github.com/lowaa/go-statechart/charttest"
)

// These tests drive the machine with no actor, clock or fakes: the effects it
// returns are plain values to compare, which is what keeping I/O out of the
// machine buys.

var errBoom = errors.New("boom")

// The plan and policy the tests use: three steps, the second gated, and a
// breach after two bad samples. The durations differ, so a fake clock's
// pending waits name the timers.
var (
	testPlan   = Plan{Steps: []int{25, 50, 100}, Gated: []int{2}}
	testPolicy = Policy{Bake: 10 * time.Minute, SampleEvery: 3 * time.Minute, MaxErrorRate: 0.01, BreachAfter: 2}
)

const (
	good = 0.001
	bad  = 0.05
)

func newMachine(t *testing.T) *Machine {
	t.Helper()
	m := NewDefinition().New(NewContext(&testPlan, &testPolicy), nil)
	res, err := m.Start(context.Background(), Start{})
	require.NoError(t, err)
	assert.Empty(t, res.Effects)
	return m
}

type move struct {
	ev      Event
	to      []State
	effects []Effect
}

func play(t *testing.T, m *Machine, moves []move) {
	t.Helper()
	for _, mv := range moves {
		res, err := m.Fire(context.Background(), mv.ev)
		require.NoError(t, err, "%#v", mv.ev)
		assert.Equal(t, mv.to, m.Configuration(), "after %#v", mv.ev)
		if len(mv.effects) == 0 {
			assert.Empty(t, res.Effects, "after %#v", mv.ev)
		} else {
			assert.Equal(t, mv.effects, res.Effects, "after %#v", mv.ev)
		}
	}
}

// Shorthands for the configurations and effects the scenarios go through.
var (
	shifting = []State{Shifting, Healthy, Pending}
	baking   = []State{Baking, Healthy, Pending}
	minute   = time.Minute
)

func bakeTimer(gen int) StartTimer   { return StartTimer{TimerBake, 10 * minute, gen} }
func sampleTimer(gen int) StartTimer { return StartTimer{TimerSample, 3 * minute, gen} }

var (
	stopBake   = StopTimer{TimerBake}
	stopSample = StopTimer{TimerSample}
)

// toFirstBake is the start of every scenario: the canary is made by attempt
// 1, step 1's weight set by attempt 2, and its bake timer, generation 2,
// armed. The sample timer is generation 1.
var toFirstBake = []move{
	{Start{}, []State{Preparing}, []Effect{CreateCanary{1}}},
	{CanaryReady{1}, shifting, []Effect{SetWeight{2, 25}, sampleTimer(1)}},
	{WeightSet{2, 25}, baking, []Effect{bakeTimer(2)}},
}

func TestMachineScenarios(t *testing.T) {
	tests := []struct {
		name  string
		moves []move
	}{
		{"a good rollout, its gated step approved and promoted", []move{
			{Timeout{TimerSample, 1}, baking, []Effect{Sample{1}, sampleTimer(3)}},
			{Sampled{1, good, nil}, baking, nil},
			{Timeout{TimerBake, 2}, shifting, []Effect{stopBake, SetWeight{3, 50}}},
			{WeightSet{3, 50}, baking, []Effect{bakeTimer(4)}},
			// Step 2 is gated: the bake ends, and starts over.
			{Timeout{TimerBake, 4}, baking, []Effect{stopBake, bakeTimer(5)}},
			// An approval of step 2 made at step 1 was too early, however late
			// it comes.
			{Approve{Call: 8, Step: 2, At: 1, By: "bob"}, baking, []Effect{
				Reply{Call: 8, Err: fmt.Errorf("%w: approved step 2, made at step 1, at step 2", ErrNotCurrent)}}},
			{Approve{Call: 9, Step: 2, At: 2, By: "alice"}, []State{Baking, Healthy, Approved}, nil},
			// Promote's reply waits for the weight.
			{Promote{Call: 7}, shifting, []Effect{stopBake, Defer{7}, SetWeight{4, 100}}},
			{WeightSet{4, 100}, baking, []Effect{Reply{Call: 7, Value: 100}, bakeTimer(6)}},
			{Timeout{TimerBake, 6}, []State{Done}, []Effect{stopSample, stopBake}},
		}},
		{"a breach rolls back", []move{
			{Timeout{TimerSample, 1}, baking, []Effect{Sample{1}, sampleTimer(3)}},
			{Sampled{1, bad, nil}, []State{Baking, Degraded, Pending}, nil},
			// While Health isn't healthy, the step doesn't promote.
			{Timeout{TimerBake, 2}, []State{Baking, Degraded, Pending}, []Effect{stopBake, bakeTimer(4)}},
			{Timeout{TimerSample, 3}, []State{Baking, Degraded, Pending}, []Effect{Sample{2}, sampleTimer(5)}},
			{Sampled{2, 0, errBoom}, []State{RollingBack}, []Effect{stopSample, stopBake, RollBack{Shifted: true}}},
			{RolledBack{}, []State{Failed}, nil},
		}},
		{"the last step doesn't finish while Health isn't healthy", []move{
			{Timeout{TimerBake, 2}, shifting, []Effect{stopBake, SetWeight{3, 50}}},
			{WeightSet{3, 50}, baking, []Effect{bakeTimer(3)}},
			{Approve{Call: 9, Step: 2, At: 2, By: "alice"}, []State{Baking, Healthy, Approved}, nil},
			{Timeout{TimerBake, 3}, shifting, []Effect{stopBake, SetWeight{4, 100}}},
			{WeightSet{4, 100}, baking, []Effect{bakeTimer(4)}},
			{Timeout{TimerSample, 1}, baking, []Effect{Sample{1}, sampleTimer(5)}},
			{Sampled{1, bad, nil}, []State{Baking, Degraded, Pending}, nil},
			{Timeout{TimerBake, 4}, []State{Baking, Degraded, Pending}, []Effect{stopBake, bakeTimer(6)}},
		}},
		{"a recovery restarts the bake", []move{
			{Timeout{TimerSample, 1}, baking, []Effect{Sample{1}, sampleTimer(3)}},
			{Sampled{1, bad, nil}, []State{Baking, Degraded, Pending}, nil},
			{Timeout{TimerSample, 3}, []State{Baking, Degraded, Pending}, []Effect{Sample{2}, sampleTimer(4)}},
			{Sampled{2, good, nil}, baking, []Effect{stopBake, bakeTimer(5)}},
			{Timeout{TimerBake, 2}, baking, nil}, // the bake that was restarted
		}},
		{"pause and resume mid-bake, every region as it was", []move{
			{Timeout{TimerSample, 1}, baking, []Effect{Sample{1}, sampleTimer(3)}},
			{Sampled{1, bad, nil}, []State{Baking, Degraded, Pending}, nil},
			{Pause{}, []State{Paused}, []Effect{stopSample, stopBake}},
			{Timeout{TimerBake, 2}, []State{Paused}, nil},
			{Sampled{1, good, nil}, []State{Paused}, nil},
			{Resume{}, []State{Baking, Degraded, Pending}, []Effect{bakeTimer(4), sampleTimer(5)}},
			{Timeout{TimerBake, 2}, []State{Baking, Degraded, Pending}, nil},
		}},
		{"a promote that can't promote is told why", []move{
			{Timeout{TimerBake, 2}, shifting, []Effect{stopBake, SetWeight{3, 50}}},
			{Promote{Call: 7}, shifting, []Effect{Reply{Call: 7, Err: ErrNotBaking}}},
			{WeightSet{3, 50}, baking, []Effect{bakeTimer(3)}},
			{Promote{Call: 8}, baking, []Effect{stopBake,
				Reply{Call: 8, Err: fmt.Errorf("%w: the step awaits approval", ErrNotPromoted)}, bakeTimer(4)}},
			{Approve{Call: 9, Step: 3, At: 2, By: "bob"}, baking, []Effect{
				Reply{Call: 9, Err: fmt.Errorf("%w: approved step 3, made at step 2, at step 2", ErrNotCurrent)}}},
		}},
		{"a shift that fails rolls back, and answers the promote waiting on it", []move{
			{Promote{Call: 7}, shifting, []Effect{stopBake, Defer{7}, SetWeight{3, 50}}},
			{ShiftFailed{2, errBoom}, shifting, nil}, // step 1's: stale
			{ShiftFailed{3, errBoom}, []State{RollingBack}, []Effect{stopSample, RollBack{Shifted: true}, Reply{Call: 7, Err: ErrRolledBack}}},
			{Promote{Call: 8}, []State{RollingBack}, []Effect{Reply{Call: 8, Err: ErrNotBaking}}},
			{Pause{}, []State{RollingBack}, nil},
			{RolledBack{errBoom}, []State{Failed}, nil},
		}},
		{"a sample that doesn't come before the next is due is bad", []move{
			{Timeout{TimerSample, 1}, baking, []Effect{Sample{1}, sampleTimer(3)}},
			{Timeout{TimerSample, 3}, []State{Baking, Degraded, Pending}, []Effect{sampleTimer(4)}},
			{Sampled{1, good, nil}, []State{Baking, Degraded, Pending}, nil}, // too late: stale
			{Timeout{TimerSample, 4}, []State{Baking, Degraded, Pending}, []Effect{Sample{2}, sampleTimer(5)}},
		}},
		{"a sample cancelled by a pause isn't awaited after it", []move{
			{Timeout{TimerSample, 1}, baking, []Effect{Sample{1}, sampleTimer(3)}},
			{Pause{}, []State{Paused}, []Effect{stopSample, stopBake}},
			{Resume{}, baking, []Effect{bakeTimer(4), sampleTimer(5)}},
			{Timeout{TimerSample, 5}, baking, []Effect{Sample{2}, sampleTimer(6)}},
		}},
		{"stale outcomes change nothing", []move{
			{WeightSet{2, 25}, baking, nil},
			{Timeout{TimerBake, 1}, baking, nil},
			{Timeout{TimerSample, 2}, baking, nil},
			{Sampled{0, bad, nil}, baking, nil},
			{CanaryReady{1}, baking, nil},
			{Start{}, baking, nil},
			{Resume{}, baking, nil},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := newMachine(t)
			play(t, m, toFirstBake)
			play(t, m, tc.moves)
		})
	}
}

// A pause cancels the work in flight, and the resume asks again: the
// cancelled attempt's outcome, which can still come, is stale.
func TestPauseAndResumeMakeTheCancelledAttemptStale(t *testing.T) {
	m := newMachine(t)
	play(t, m, []move{
		{Start{}, []State{Preparing}, []Effect{CreateCanary{1}}},
		{Pause{}, []State{Paused}, nil},
		{Resume{}, []State{Preparing}, []Effect{CreateCanary{2}}},
		{CanaryFailed{1, errBoom}, []State{Preparing}, nil},
		{CanaryReady{1}, []State{Preparing}, nil},
		{CanaryReady{2}, shifting, []Effect{SetWeight{3, 25}, sampleTimer(1)}},
		{Pause{}, []State{Paused}, []Effect{stopSample}},
		{Resume{}, shifting, []Effect{SetWeight{4, 25}, sampleTimer(2)}},
		{ShiftFailed{3, errBoom}, shifting, nil},
		{WeightSet{3, 25}, shifting, nil},
		{WeightSet{4, 25}, baking, []Effect{bakeTimer(3)}},
	})
}

// A create that fails may have left part of a canary: it rolls back, which
// deletes it.
func TestAFailedCreateRollsBack(t *testing.T) {
	m := newMachine(t)
	play(t, m, []move{
		{Start{}, []State{Preparing}, []Effect{CreateCanary{1}}},
		{CanaryFailed{1, errBoom}, []State{RollingBack}, []Effect{RollBack{}}},
		{RolledBack{}, []State{Failed}, nil},
	})
}

// Approved left over from step 1, which a restart can restore when the
// store refused the row of its reset, is put right by Recover, and doesn't
// let gated step 2 promote before it.
func TestAStaleApprovalIsNotStep2s(t *testing.T) {
	c := populated()
	c.Promoting, c.Approvals = 0, []int{1}
	m, err := NewDefinition().Restore(c, &Snapshot{Leaves: []State{Baking, Healthy, Approved}}, nil)
	require.NoError(t, err)
	gen, _ := m.Context().Timers.Gen(TimerBake)
	_, err = m.Fire(context.Background(), Timeout{TimerBake, gen})
	require.NoError(t, err)
	assert.Equal(t, 2, m.Context().Step, "waits for step 2's approval")

	_, err = m.Fire(context.Background(), Recover{})
	require.NoError(t, err)
	assert.Equal(t, []State{Baking, Healthy, Pending}, m.Configuration())
}

// An approval of step 2 that comes while Approved is still step 1's, before
// any Recover, is recorded: the region already says Approved, but the step
// isn't, until this.
func TestAnApprovalOverAStaleOneCounts(t *testing.T) {
	c := populated()
	c.Promoting, c.Approvals = 0, []int{1}
	m, err := NewDefinition().Restore(c, &Snapshot{Leaves: []State{Baking, Healthy, Approved}}, nil)
	require.NoError(t, err)
	res, err := m.Fire(context.Background(), Approve{Call: 9, Step: 2, At: 2, By: "alice"})
	require.NoError(t, err)
	assert.Empty(t, res.Effects, "no refusal")
	assert.Equal(t, []int{1, 2}, m.Context().Approvals)

	gen, _ := m.Context().Timers.Gen(TimerBake)
	_, err = m.Fire(context.Background(), Timeout{TimerBake, gen})
	require.NoError(t, err)
	assert.Equal(t, 3, m.Context().Step, "step 2 promotes")
}

func TestRecoverRestartsTheWorkOfWhereItWas(t *testing.T) {
	m := newMachine(t)
	play(t, m, toFirstBake)
	restored, err := NewDefinition().Restore(m.Context().Clone(), m.Snapshot(), nil)
	require.NoError(t, err)
	play(t, restored, []move{
		{Recover{}, baking, []Effect{stopSample, stopBake, bakeTimer(3), sampleTimer(4)}},
		{Timeout{TimerBake, 2}, baking, nil}, // from before the restart
	})
}

// Approved is only while a step is in progress: a gated last step, approved,
// is no longer approved once the rollout is done.
func TestDoneIsNotApproved(t *testing.T) {
	plan := Plan{Steps: []int{50, 100}, Gated: []int{2}}
	m := NewDefinition().New(NewContext(&plan, &testPolicy), nil)
	_, err := m.Start(context.Background(), Start{})
	require.NoError(t, err)
	play(t, m, []move{
		{Start{}, []State{Preparing}, []Effect{CreateCanary{1}}},
		{CanaryReady{1}, shifting, []Effect{SetWeight{2, 50}, sampleTimer(1)}},
		{WeightSet{2, 50}, baking, []Effect{bakeTimer(2)}},
		{Timeout{TimerBake, 2}, shifting, []Effect{stopBake, SetWeight{3, 100}}},
		{WeightSet{3, 100}, baking, []Effect{bakeTimer(3)}},
		{Approve{Call: 9, Step: 2, At: 2, By: "alice"}, []State{Baking, Healthy, Approved}, nil},
	})
	assert.True(t, statusOf(m, m.Context()).Approved)
	play(t, m, []move{{Timeout{TimerBake, 3}, []State{Done}, []Effect{stopSample, stopBake}}})
	assert.Equal(t, Status{Phase: PhaseDone, Step: 2, Weight: 100}, statusOf(m, m.Context()))
}

func TestStatusOf(t *testing.T) {
	m := newMachine(t)
	assert.Equal(t, Status{Phase: PhaseIdle}, statusOf(m, m.Context()))
	play(t, m, toFirstBake)
	play(t, m, []move{{Approve{Call: 1, Step: 1, At: 1, By: "alice"}, []State{Baking, Healthy, Approved}, nil}})
	st := statusOf(m, m.Context())
	assert.Equal(t, Status{Phase: PhaseBaking, Step: 1, Weight: 25, Health: Healthy, Approved: true}, st)
	assert.Equal(t, "baking, step 1 at 25%, Healthy, approved", st.String())
	assert.Equal(t, "idle, step 0 at 0%", Status{Phase: PhaseIdle}.String())
	assert.Equal(t, "Phase(0)", Phase(0).String())
}

func TestPlanValidate(t *testing.T) {
	assert.NoError(t, testPlan.Validate())
	for _, p := range []Plan{
		{},
		{Steps: []int{50, 25, 100}},
		{Steps: []int{0, 100}},
		{Steps: []int{50, 101}},
		{Steps: []int{25, 50}},
		{Steps: []int{50, 100}, Gated: []int{3}},
		{Steps: []int{50, 100}, Gated: []int{0}},
	} {
		assert.Error(t, p.Validate(), "%v", p)
	}
}

func populated() *Context {
	c := NewContext(&testPlan, &testPolicy)
	c.Step, c.Weight, c.Bad, c.Sample, c.Promoting, c.Attempt = 2, 50, 1, 4, 7, 3
	c.Approvals = []int{2}
	c.Timers.Arm(TimerBake)
	c.Timers.Arm(TimerSample)
	return c
}

func TestContextCloneIsDeep(t *testing.T) {
	charttest.AssertDeepClone(t, populated())
}

func TestStateNamesRoundTrip(t *testing.T) {
	for _, s := range NewDefinition().States() {
		b, err := s.MarshalText()
		require.NoError(t, err)
		var back State
		require.NoError(t, back.UnmarshalText(b))
		assert.Equal(t, s, back)
	}
	_, err := State(0).MarshalText()
	require.Error(t, err)
	var s State
	assert.Error(t, s.UnmarshalText([]byte("Nowhere")))
	assert.Equal(t, "State(99)", State(99).String())
	assert.Equal(t, "Kind(0)", Kind(0).String())
}

// The exhaustive exploration fires every event, in its current and stale
// forms, in every configuration reached, and checks the rules every step
// must keep. No problem is allowed: an event a state has no use for is
// declared Ignore.
func TestExhaustive(t *testing.T) {
	charttest.AssertExhaustive(t, NewDefinition(), exploration())
}

func exploration() *charttest.Exploration[State, Event, *Context, Effect] {
	return &charttest.Exploration[State, Event, *Context, Effect]{
		NewCtx: func() *Context { return NewContext(&testPlan, &testPolicy) },
		// The step, the weight, the run of bad samples, the approvals, and
		// whether a sample is awaited, decide what the machine does next, and
		// are bounded; the counters and generations only grow, and are left
		// out.
		Key: func(c *Context) string {
			return fmt.Sprint(c.Step, c.Weight, c.Bad, c.Approvals, c.Promoting != 0, c.Sample > c.Judged)
		},
		Start: Start{},
		Events: []Event{
			Start{}, Pause{}, Resume{}, Abort{Reason: "by hand"}, Recover{}, Promote{Call: 7},
			RolledBack{}, RolledBack{Err: errBoom}, RestartBake{}, StepStarted{},
		},
		EventsFor: currentAndStale,
		From:      seeds(),
		Reach: []State{Idle, Preparing, Shifting, Baking, Healthy, Degraded, Breached,
			Pending, Approved, Paused, RollingBack, Done, Failed},
		Invariant: invariant,
		Step:      stepRules,
		OnCommit:  commitRules,
	}
}

func currentAndStale(c *Context) []Event {
	var events []Event
	for _, name := range []TimerName{TimerBake, TimerSample} {
		gen, _ := c.Timers.Gen(name) // a timer that isn't armed has no current generation: 0 is stale too
		events = append(events, Timeout{name, gen}, Timeout{name, gen - 1})
	}
	for _, seq := range []int{c.Sample, c.Sample - 1} {
		events = append(events, Sampled{seq, good, nil}, Sampled{seq, bad, nil}, Sampled{seq, 0, errBoom})
	}
	weight := 0
	if c.Step > 0 {
		weight = c.weightOf(c.Step)
	}
	for _, a := range []int{c.Attempt, c.Attempt - 1} {
		events = append(events, CanaryReady{a}, CanaryFailed{a, errBoom}, WeightSet{a, weight}, ShiftFailed{a, errBoom})
	}
	// An approval of the current step made now, one of the next made too
	// early, and one of the current step made while the one before was.
	return append(events, Approve{Call: 9, Step: c.Step, At: c.Step, By: "alice"},
		Approve{Call: 9, Step: c.Step + 1, At: c.Step, By: "alice"}, Approve{Call: 9, Step: c.Step, At: c.Step - 1, By: "alice"})
}

// seeds are configurations the events alone never leave the machine in, but
// a restart can restore: a microstep's row saved, and the store refusing the
// next, raised one's, before the controller closed.
//   - A breach raises its Abort in the same Fire, so Breached is never where a
//     Fire ends; but the breach's row can be the last saved.
//   - The step after an approved one raises StepStarted to reset Approval, so
//     Approved at step 2 with only step 1 approved can be the last saved.
func seeds() []charttest.Seed[State, *Context] {
	breached := populated()
	breached.Bad, breached.Promoting = 2, 0
	paused := populated()
	paused.Promoting = 0
	stale := populated()
	stale.Promoting, stale.Approvals = 0, []int{1}
	// At the last step, where Advance's next branch is to finish.
	last := populated()
	last.Promoting, last.Step, last.Weight, last.Bad = 0, 3, 100, 1
	lastBreached := last.Clone()
	lastBreached.Bad = 2
	return []charttest.Seed[State, *Context]{
		{Snapshot: &Snapshot{Leaves: []State{Baking, Degraded, Pending}}, Ctx: last},
		{Snapshot: &Snapshot{Leaves: []State{Baking, Breached, Pending}}, Ctx: lastBreached},
		{Snapshot: &Snapshot{Leaves: []State{Baking, Breached, Approved}}, Ctx: breached},
		{Snapshot: &Snapshot{Leaves: []State{Shifting, Breached, Pending}}, Ctx: breached},
		{Snapshot: &Snapshot{Leaves: []State{Paused}, History: map[State][]State{
			Rollout: {Baking, Degraded, Approved},
		}}, Ctx: paused},
		{Snapshot: &Snapshot{Leaves: []State{Baking, Healthy, Approved}}, Ctx: stale},
		{Snapshot: &Snapshot{Leaves: []State{Shifting, Healthy, Approved}}, Ctx: stale},
	}
}

// invariant: the weight never exceeds 100, nor the current step's weight,
// and every gated step passed was approved.
func invariant(v statechart.View[State], c *Context) error {
	limit := 0
	if c.Step > 0 {
		limit = c.weightOf(c.Step)
	}
	switch {
	case c.Weight > 100:
		return fmt.Errorf("weight %d over 100", c.Weight)
	case c.Weight > limit:
		return fmt.Errorf("weight %d over step %d's %d", c.Weight, c.Step, limit)
	}
	for _, g := range c.Plan.Gated {
		passed := g < c.Step || g == c.Step && v.Is(Done)
		if passed && !slices.Contains(c.Approvals, g) {
			return fmt.Errorf("gated step %d passed, approved %v", g, c.Approvals)
		}
	}
	return nil
}

// stepRules: no step sets the weight twice, as a shift and a rollback both
// do, and none from a configuration where Health is Breached sends the
// canary more traffic: nothing is promoted while it's breached.
func stepRules(s *charttest.Step[State, Event, *Context, Effect]) error {
	breached := slices.Contains(s.From.Leaves, Breached)
	n := 0
	for _, f := range s.Effects {
		switch f := f.(type) {
		case SetWeight:
			n++
			if breached {
				return fmt.Errorf("%T sets the weight to %d while breached", s.Event, f.Weight)
			}
		case RollBack:
			n++
		}
	}
	if n > 1 {
		return fmt.Errorf("%T sets the weight %d times: %v", s.Event, n, s.Effects)
	}
	return nil
}

// commitRules are the rules checked on every commit: OnCommit takes one hook.
func commitRules(ctx context.Context, c *statechart.Commit[State, Event, *Context]) error {
	return errors.Join(noPromotionWhileUnhealthy(c), rowsHaveTheirRegionsNotes(ctx, c))
}

// noPromotionWhileUnhealthy: no microstep from Degraded or Breached moves
// on to a later step, or finishes. The step needs the context from before the
// microstep, which a commit has and a Step doesn't; finishing keeps the step,
// so it is seen in the configuration reached.
func noPromotionWhileUnhealthy(c *statechart.Commit[State, Event, *Context]) error {
	if c.Start || !slices.ContainsFunc(c.From.Leaves, func(s State) bool { return s == Degraded || s == Breached }) {
		return nil
	}
	switch {
	case c.After.Step > c.Before.Step:
		return fmt.Errorf("promoted to step %d from %v", c.After.Step, c.From.Leaves)
	case slices.Contains(c.To.Leaves, Done):
		return fmt.Errorf("finished at step %d from %v", c.After.Step, c.From.Leaves)
	}
	return nil
}

// rowsHaveTheirRegionsNotes maps every commit to its audit row, and checks
// that the row has all its notes, each under its own region, and that every
// choice the machine went through said why.
func rowsHaveTheirRegionsNotes(_ context.Context, c *statechart.Commit[State, Event, *Context]) error {
	row := rowOf(c)
	want := map[State][]string{}
	for _, n := range c.Notes {
		region := n.Region
		if region != Traffic && region != Health {
			region = 0 // the rest
		}
		want[region] = append(want[region], n.Text)
	}
	got := map[State][]string{Traffic: row.Traffic, Health: row.Health, 0: row.Notes}
	for region, notes := range got {
		if !slices.Equal(want[region], notes) {
			return fmt.Errorf("%v notes %q, want %q", region, notes, want[region])
		}
	}
	for _, t := range c.Taken {
		if len(t.Branches) > 0 && len(got[t.Region]) == 0 {
			return fmt.Errorf("%s took %v and noted nothing in %v", t.Name, t.Branches, t.Region)
		}
	}
	if !slices.Equal(row.Snapshot.Leaves, c.To.Leaves) || row.Context == c.After {
		return errors.New("the row has the wrong snapshot, or the live context")
	}
	return nil
}

func TestDefinitionDescribesTheRollout(t *testing.T) {
	d := NewDefinition().Describe()
	for _, want := range []string{"Progressing (parallel)", "Advance (choice)", "RolloutH (deep history)",
		"1. health isn't healthy", "3. recovered"} {
		assert.Contains(t, d, want)
	}
}
