package charttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/lowaa/go-statechart"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type (
	tact  = statechart.Action[string, ev, *tctx, string]
	tstep = Step[string, ev, *tctx, string]
)

// finishing is Root{A, B}: A says hello on entry, a moves to B, and b in B
// finishes twice, once in its own action and once through the event it
// raises, which a rule about one step's effects should catch.
func finishing(t *testing.T) *tdef {
	t.Helper()
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"},
			{ID: "A", Parent: "Root", Entry: []tact{{Name: "hello", Fn: func(_ context.Context, _ *tctx, _ ev, o statechart.Out[string, ev, string]) { o.Emit("hello") }}}},
			{ID: "B", Parent: "Root"},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "a", To: "B", Emit: []string{"moved"}},
			{From: "B", On: "b", Type: statechart.Internal, Do: []tact{{Name: "finish and again", Fn: func(_ context.Context, _ *tctx, _ ev, o statechart.Out[string, ev, string]) {
				o.Emit("finish")
				o.Raise("f")
			}}}},
			{From: "B", On: "f", Type: statechart.Internal, Emit: []string{"finish"}},
		},
	})
	require.NoError(t, err)
	return def
}

func finishOnce(s *tstep) error {
	if n := len(slices.DeleteFunc(slices.Clone(s.Effects), func(f string) bool { return f != "finish" })); n > 1 {
		return fmt.Errorf("finished %d times", n)
	}
	return nil
}

func stepProblems(r *Report[string, ev]) (out []Problem[string, ev]) {
	for _, p := range r.Problems {
		if errors.Is(p.Err, ErrStep) {
			out = append(out, p)
		}
	}
	return out
}

// Step sees each event's effects, its raised events' included, Start's too,
// so a rule about what one step does is checked on every step.
func TestStepSeesEachStepsEffects(t *testing.T) {
	for _, workers := range []int{1, 8} {
		t.Run(fmt.Sprintf("%d workers", workers), func(t *testing.T) {
			var seen []string
			r := Exhaust(finishing(t), &Exploration[string, ev, *tctx, string]{
				NewCtx: newCtx, Events: []ev{"a", "b"}, Workers: workers,
				Step: func(s *tstep) error {
					from := "start"
					if s.Start {
						assert.Empty(t, s.From.Leaves, "Start's From is empty, as a Commit's is")
					} else {
						from = s.From.Leaves[0]
					}
					s.Ctx.N = 99 // a copy: changing it changes nothing explored
					seen = append(seen, fmt.Sprintf("%s:%s %v -> %v", from, s.Event, s.Effects, s.To.Configuration()))
					return finishOnce(s)
				},
			})
			assert.Equal(t, []string{"start: [hello] -> [A]", "A:a [moved] -> [B]", "B:b [finish finish] -> [B]"}, seen,
				"each step that succeeded, once, in exploration order")
			ps := stepProblems(r)
			require.Len(t, ps, 1)
			assert.NotErrorIs(t, ps[0].Err, ErrInvariant, "told apart from an invariant's")
			assert.Equal(t, []string{"B"}, ps[0].Snapshot.Leaves)
			assert.Equal(t, ev("b"), ps[0].Event)
			assert.Equal(t, []string{"B"}, ps[0].Reached.Leaves)
			assert.ErrorContains(t, ps[0].Err, "finished 2 times")
		})
	}
}

// A broken rule on Start's step is reported at the configuration it
// reached, as there's none it was fired in.
func TestStepOnStart(t *testing.T) {
	r := Exhaust(finishing(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("go"),
		Step: func(s *tstep) error {
			if slices.Contains(s.Effects, "hello") {
				return errors.New("no hellos")
			}
			return nil
		},
	})
	ps := stepProblems(r)
	require.Len(t, ps, 1)
	assert.Equal(t, ev("go"), ps[0].Event)
	assert.Equal(t, []string{"A"}, ps[0].Snapshot.Leaves)
	assert.Equal(t, []string{"A"}, ps[0].Reached.Leaves)
}

// OnCommit runs the owner's hook on every explored step, one call at a time
// whatever the workers, and a refusal is a problem.
func TestOnCommitRunsOnEveryExploredStep(t *testing.T) {
	for _, workers := range []int{1, 8} {
		t.Run(fmt.Sprintf("%d workers", workers), func(t *testing.T) {
			commits := map[string]int{} // TestOnCommitIsCalledOneAtATime is the one with calls to serialise
			r := Exhaust(finishing(t), &Exploration[string, ev, *tctx, string]{
				NewCtx: newCtx, Events: []ev{"a", "b"}, Workers: workers,
				OnCommit: func(_ context.Context, c *statechart.Commit[string, ev, *tctx]) error {
					commits[string(c.Event)]++
					if c.Event == "f" {
						return errors.New("no row for f")
					}
					return nil
				},
			})
			assert.Equal(t, map[string]int{"": 1, "a": 1, "b": 1, "f": 1}, commits, "Start's, a's, and b's with its raised f")
			var refused []string
			for _, p := range r.Problems {
				if errors.Is(p.Err, statechart.ErrCommit) {
					refused = append(refused, fmt.Sprintf("%s:%s %v", p.Snapshot.Leaves[0], p.Event, p.Err))
				}
			}
			assert.Equal(t, []string{"B:b statechart: commit failed: no row for f"}, refused)
		})
	}
}

// With many workers, the hook is still called one call at a time: the
// counter it bumps is unguarded, so the race detector would see otherwise.
func TestOnCommitIsCalledOneAtATime(t *testing.T) {
	def, events := ringRegions(t, 3, 4)
	n := 0
	r := Exhaust(def, &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: events, Workers: 8,
		OnCommit: func(context.Context, *statechart.Commit[string, ev, *tctx]) error { n++; return nil },
	})
	assert.Greater(t, r.Configurations, 32, "enough for batches across the workers")
	assert.Equal(t, 1+r.Events-len(r.Problems), n, "Start's, then one per event that went through")
}

// Seeds aren't steps: no event reached them, so Step isn't given them.
func TestStepIsntGivenSeeds(t *testing.T) {
	steps := 0
	Exhaust(finishing(t), &Exploration[string, ev, *tctx, string]{
		From:  []Seed[string, *tctx]{{Snapshot: &statechart.Snapshot[string]{Leaves: []string{"B"}}, Ctx: &tctx{}}},
		Step:  func(*tstep) error { steps++; return nil },
		Limit: 1,
	})
	assert.Zero(t, steps, "the seed's configuration was explored with no events")
}

// The report says how big the exploration was.
func TestTheReportCountsConfigurationsAndEvents(t *testing.T) {
	r := Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents})
	assert.Equal(t, 3, r.Configurations)
	assert.Equal(t, 6, r.Events, "both events in A, B and C")
	r = Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 2})
	assert.Equal(t, 2, r.Configurations, "cut off by the limit")
	assert.Equal(t, 4, r.Events)
	r = Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: abEvents,
		EventsFor: func(*tctx) []ev { return []ev{"x"} },
	})
	assert.Equal(t, 9, r.Events, "EventsFor's count too")
}

// A Start that fails doesn't stop the seeds being explored.
func TestSeedsAreExploredWhenStartFails(t *testing.T) {
	r := Exhaust(raising(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"loop"},
		From: []Seed[string, *tctx]{{Snapshot: &statechart.Snapshot[string]{Leaves: []string{"A"}}, Ctx: &tctx{}}},
	})
	require.NotEmpty(t, r.Problems)
	assert.ErrorIs(t, r.Problems[0].Err, statechart.ErrLivelock, "Start's")
	assert.Equal(t, 1, r.Configurations, "the seed, explored all the same")
}

// When workers panic in several configurations of one batch, the caller
// gets the panic of the first in exploration order, as one goroutine would.
func TestTheFirstPanicReachesTheCaller(t *testing.T) {
	panicky := func(_ context.Context, _ *tctx, _ ev, o statechart.Out[string, ev, string]) {
		panic(o.Configuration()[0])
	}
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"},
			{ID: "A", Parent: "Root"}, {ID: "B", Parent: "Root"}, {ID: "C", Parent: "Root"}, {ID: "D", Parent: "Root"},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "b", To: "B"}, {From: "A", On: "c", To: "C"}, {From: "A", On: "d", To: "D"},
			{From: "B", On: "x", Type: statechart.Internal, Do: []tact{{Name: "panic", Fn: panicky}}},
			{From: "C", On: "x", Type: statechart.Internal, Do: []tact{{Name: "panic", Fn: panicky}}},
			{From: "D", On: "x", Type: statechart.Internal, Do: []tact{{Name: "panic", Fn: panicky}}},
		},
	})
	require.NoError(t, err)
	for range 50 { // the workers race; the answer mustn't
		assert.PanicsWithValue(t, "B", func() {
			Exhaust(def, &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Events: []ev{"b", "c", "d", "x"}, Workers: 8})
		})
	}
}

// A worker that has claimed a configuration runs it, even when another's
// failure comes in between: held in that window until the later
// configuration has failed, the first still runs, and its panic is the one
// passed on.
func TestAClaimedConfigurationRunsAfterAnotherFails(t *testing.T) {
	failedLater := make(chan struct{})
	panicky := func(_ context.Context, _ *tctx, _ ev, o statechart.Out[string, ev, string]) {
		s := o.Configuration()[0]
		if s == "C" {
			close(failedLater)
		}
		panic(s)
	}
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"},
			{ID: "A", Parent: "Root"}, {ID: "B", Parent: "Root"}, {ID: "C", Parent: "Root"},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "b", To: "B"}, {From: "A", On: "c", To: "C"},
			{From: "B", On: "x", Type: statechart.Internal, Do: []tact{{Name: "panic", Fn: panicky}}},
			{From: "C", On: "x", Type: statechart.Internal, Do: []tact{{Name: "panic", Fn: panicky}}},
		},
	})
	require.NoError(t, err)
	var once sync.Once
	claimed = func(i int) {
		if i == 0 && len(failedLater) == 0 { // B's, in the level [B C]
			once.Do(func() { <-failedLater })
		}
	}
	defer func() { claimed = nil }()
	assert.PanicsWithValue(t, "B", func() {
		Exhaust(def, &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Events: []ev{"b", "c", "x"}, Workers: 2})
	})
}
