package charttest

import (
	"context"
	"fmt"
	"testing"

	"github.com/lowaa/go-statechart"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ev string

func (e ev) Kind() string { return string(e) }

type tctx struct{ N int }

func (c *tctx) Clone() *tctx { d := *c; return &d }

type tdef = statechart.Definition[string, string, ev, *tctx, string]

// chain is Root -> A -a-> B -b-> C; C handles nothing, so C is reachable only
// after two events.
func chain(t *testing.T) *tdef {
	t.Helper()
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"},
			{ID: "A", Parent: "Root"}, {ID: "B", Parent: "Root"}, {ID: "C", Parent: "Root"},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "a", To: "B"}, {From: "B", On: "b", To: "C"},
		},
	})
	require.NoError(t, err)
	return def
}

func newCtx() *tctx { return &tctx{} }

var abEvents = []ev{"a", "b"}

func summary(r *Report[string, ev]) (out []string) {
	for _, p := range r.Problems {
		out = append(out, p.Snapshot.Leaves[0]+":"+string(p.Event))
	}
	return out
}

func TestExhaustReportsUnhandledPerState(t *testing.T) {
	r := Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 0})
	assert.Equal(t, []string{"A:b", "B:a", "C:a", "C:b"}, summary(r))
	assert.Equal(t, []string{"A", "B", "C"}, r.Visited)
	for _, p := range r.Problems {
		assert.ErrorIs(t, p.Err, statechart.ErrUnhandled)
	}
}

func TestExhaustFindsConfigurationsReachableAfterTwoEvents(t *testing.T) {
	ps := Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 0})
	assert.Contains(t, summary(ps), "C:a")
}

func TestExhaustLimitStops(t *testing.T) {
	ps := Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 1})
	assert.Equal(t, []string{"A:b"}, summary(ps), "only A was explored")

	ps = Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 2})
	assert.Equal(t, []string{"A:b", "B:a"}, summary(ps))
}

func TestExhaustIsDeterministic(t *testing.T) {
	first := summary(Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 0}))
	for range 5 {
		assert.Equal(t, first, summary(Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 0})))
	}
}

func TestExhaustReportsAmbiguity(t *testing.T) {
	yes := statechart.Guard[string, ev, *tctx]{Name: "yes", Fn: func(*tctx, ev, statechart.View[string]) bool { return true }}
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"}, {ID: "A", Parent: "Root"},
			{ID: "B", Parent: "Root"}, {ID: "C", Parent: "Root"},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "a", When: yes, To: "B"}, {From: "A", On: "a", When: yes, To: "C"},
		},
	})
	require.NoError(t, err)
	ps := Exhaust(def, &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: []ev{"a"}, Limit: 0})
	require.Len(t, ps.Problems, 1)
	assert.ErrorIs(t, ps.Problems[0].Err, statechart.ErrAmbiguous)
}

func TestAssertExhaustiveFiltersWithAllow(t *testing.T) {
	f := &fakeTB{}
	assert.False(t, AssertExhaustive(f, chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents}))
	assert.Len(t, f.errs, 4)
	assert.Contains(t, f.errs[0], "event b in [A]")

	f = &fakeTB{}
	assert.True(t, AssertExhaustive(f, chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Allow: []func(Problem[string, ev]) bool{IsUnhandled[string, ev]}}))
	assert.Empty(t, f.errs)

	f = &fakeTB{}
	onlyC := func(p Problem[string, ev]) bool { return p.Snapshot.Leaves[0] == "C" }
	assert.False(t, AssertExhaustive(f, chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Allow: []func(Problem[string, ev]) bool{onlyC}}))
	assert.Len(t, f.errs, 2)
}

// counting is Root -> A -tick(N<2)-> A, and A -done(N>=2)-> Done: Done is
// reachable only by carrying the counter across the ticks.
func counting(t *testing.T) *tdef {
	t.Helper()
	low := statechart.Guard[string, ev, *tctx]{Name: "low", Fn: func(c *tctx, _ ev, _ statechart.View[string]) bool { return c.N < 2 }}
	high := statechart.Guard[string, ev, *tctx]{Name: "high", Fn: func(c *tctx, _ ev, _ statechart.View[string]) bool { return c.N >= 2 }}
	inc := statechart.Action[string, ev, *tctx, string]{Name: "inc", Fn: func(_ context.Context, c *tctx, _ ev, _ statechart.Out[string, ev, string]) { c.N++ }}
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"},
			{ID: "A", Parent: "Root"}, {ID: "Done", Parent: "Root"},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "tick", When: low, Type: statechart.Internal, Do: []statechart.Action[string, ev, *tctx, string]{inc}},
			{From: "A", On: "done", When: high, To: "Done"},
		},
	})
	require.NoError(t, err)
	return def
}

func TestExhaustCarriesTheContext(t *testing.T) {
	x := &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"tick", "done"},
		Key: func(c *tctx) string { return fmt.Sprint(c.N) },
	}
	r := Exhaust(counting(t), x)
	assert.Contains(t, r.Visited, "Done")

	x.Reach = []string{"Done", "Root"}
	assert.True(t, AssertExhaustive(&fakeTB{}, counting(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: x.Events, Key: x.Key, Reach: x.Reach,
		Allow: []func(Problem[string, ev]) bool{IsUnhandled[string, ev]},
	}))
}

func TestExhaustWithoutKeyFirstContextWins(t *testing.T) {
	r := Exhaust(counting(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: []ev{"tick", "done"}})
	assert.NotContains(t, r.Visited, "Done", "A is explored once, with N == 0")
}

func TestAssertExhaustiveFailsOnUnreachedStates(t *testing.T) {
	f := &fakeTB{}
	ok := AssertExhaustive(f, chain(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"a"}, Reach: []string{"B", "C"},
		Allow: []func(Problem[string, ev]) bool{IsUnhandled[string, ev]},
	})
	assert.False(t, ok)
	assert.Equal(t, []string{"state C was never visited"}, f.errs)
}

// raising is Root -> A, where entering A raises "loop" and "loop" raises
// itself, so Start never settles.
func raising(t *testing.T) *tdef {
	t.Helper()
	loop := statechart.Action[string, ev, *tctx, string]{Name: "loop", Fn: func(_ context.Context, _ *tctx, _ ev, out statechart.Out[string, ev, string]) { out.Raise("loop") }}
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"},
			{ID: "A", Parent: "Root", Entry: []statechart.Action[string, ev, *tctx, string]{loop}},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "loop", Type: statechart.Internal, Do: []statechart.Action[string, ev, *tctx, string]{loop}},
		},
	})
	require.NoError(t, err)
	return def
}

func TestExhaustReportsAStartThatFails(t *testing.T) {
	x := &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Reach: []string{"A"}}
	r := Exhaust(raising(t), x)
	require.Len(t, r.Problems, 1)
	assert.Nil(t, r.Problems[0].Snapshot)
	assert.Equal(t, ev("start"), r.Problems[0].Event)
	assert.ErrorIs(t, r.Problems[0].Err, statechart.ErrLivelock)
	assert.Empty(t, r.Visited, "nothing was explored")

	f := &fakeTB{}
	assert.False(t, AssertExhaustive(f, raising(t), x))
	require.Len(t, f.errs, 2)
	assert.Contains(t, f.errs[0], "event start in []")
	assert.Equal(t, "state A was never visited", f.errs[1])
}

// regions is Root -> C{P{R1{x1,y1}, R2{x2,y2}}, CH, Away}: two leaves are
// active at once, and a deep history remembers them when C is left.
func regions(t *testing.T) *tdef {
	t.Helper()
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "C"},
			{ID: "C", Parent: "Root", Type: statechart.Composite, Initial: "P"},
			{ID: "P", Parent: "C", Type: statechart.Parallel},
			{ID: "R1", Parent: "P", Type: statechart.Composite, Initial: "x1"},
			{ID: "x1", Parent: "R1"}, {ID: "y1", Parent: "R1"},
			{ID: "R2", Parent: "P", Type: statechart.Composite, Initial: "x2"},
			{ID: "x2", Parent: "R2"}, {ID: "y2", Parent: "R2"},
			{ID: "CH", Parent: "C", Type: statechart.DeepHistory},
			{ID: "Away", Parent: "Root"},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "x1", On: "a", To: "y1"}, {From: "x2", On: "b", To: "y2"},
			{From: "C", On: "away", To: "Away"}, {From: "Away", On: "back", To: "CH"},
		},
	})
	require.NoError(t, err)
	return def
}

func TestExhaustTellsConfigurationsApartByHistory(t *testing.T) {
	r := Exhaust(regions(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: []ev{"a", "b", "away", "back"}})
	assert.Equal(t, []string{"x1", "x2", "y1", "y2", "Away"}, r.Visited, "every leaf is visited")

	// Away is reached with each of the four recorded configurations of C, and
	// is explored once for each, but only if the history is part of the key.
	away := 0
	for _, p := range r.Problems {
		if p.Snapshot.Leaves[0] == "Away" {
			away++
		}
	}
	assert.Equal(t, 3*4, away, "a, b and away are unhandled in each of four Away configurations")
}

// A Limit that cuts the exploration short says so, and AssertExhaustive
// fails it unless the test allows it: a limit too low is no proof.
func TestATruncatedExplorationSaysSo(t *testing.T) {
	x := func(limit int) *Exploration[string, ev, *tctx, string] {
		return &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: limit,
			Allow: []func(Problem[string, ev]) bool{IsUnhandled[string, ev]}}
	}
	assert.True(t, Exhaust(chain(t), x(2)).Truncated)
	assert.False(t, Exhaust(chain(t), x(3)).Truncated, "a limit the exploration ends at")
	assert.False(t, Exhaust(chain(t), x(0)).Truncated)

	f := &fakeTB{}
	assert.False(t, AssertExhaustive(f, chain(t), x(2)))
	assert.Equal(t, []string{"the exploration stopped at Limit 2 with configurations unexplored: raise Limit, or set AllowTruncated"}, f.errs)
	allowed := x(2)
	allowed.AllowTruncated = true
	f = &fakeTB{}
	assert.True(t, AssertExhaustive(f, chain(t), allowed), f.all())
}

// A limit that cuts a level partway is a truncation too, though what was
// explored reached nothing new: here A's two dead ends, and two seeds.
func TestATruncationMidLevel(t *testing.T) {
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"},
			{ID: "A", Parent: "Root"}, {ID: "B", Parent: "Root"}, {ID: "C", Parent: "Root"},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "a", To: "B"}, {From: "A", On: "b", To: "C"},
		},
	})
	require.NoError(t, err)
	r := Exhaust(def, &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Events: abEvents, Limit: 2})
	assert.Equal(t, 2, r.Configurations)
	assert.True(t, r.Truncated, "C, in the level cut, was never explored")

	seed := func(s string) Seed[string, *tctx] {
		return Seed[string, *tctx]{Snapshot: &statechart.Snapshot[string]{Leaves: []string{s}}, Ctx: &tctx{}}
	}
	r = Exhaust(def, &Exploration[string, ev, *tctx, string]{Events: abEvents, Limit: 1, From: []Seed[string, *tctx]{seed("B"), seed("C")}})
	assert.True(t, r.Truncated, "seed C was never explored")
	r = Exhaust(def, &Exploration[string, ev, *tctx, string]{Events: abEvents, Limit: 2, From: []Seed[string, *tctx]{seed("B"), seed("C")}})
	assert.False(t, r.Truncated, "both seeds, at exactly the limit")
}
