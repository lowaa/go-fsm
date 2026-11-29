package fsmtest

import (
	"testing"

	"github.com/lowaa/go-fsm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ev string

func (e ev) Kind() string { return string(e) }

type tctx struct{ N int }

func (c *tctx) Clone() *tctx { d := *c; return &d }

type tdef = fsm.Definition[string, string, ev, *tctx, string]

// chain is Root -> A -a-> B -b-> C; C handles nothing, so C is reachable only
// after two events.
func chain(t *testing.T) *tdef {
	t.Helper()
	def, err := fsm.Define(&fsm.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []fsm.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: fsm.Composite, Initial: "A"},
			{ID: "A", Parent: "Root"}, {ID: "B", Parent: "Root"}, {ID: "C", Parent: "Root"},
		},
		Transitions: []fsm.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "a", To: "B"}, {From: "B", On: "b", To: "C"},
		},
	})
	require.NoError(t, err)
	return def
}

func newCtx() *tctx { return &tctx{} }

var abEvents = []ev{"a", "b"}

func summary(ps []Problem[string, ev]) (out []string) {
	for _, p := range ps {
		out = append(out, p.Snapshot.Leaves[0]+":"+string(p.Event))
	}
	return out
}

func TestExhaustReportsUnhandledPerState(t *testing.T) {
	ps := Exhaust(chain(t), &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 0})
	assert.Equal(t, []string{"A:b", "B:a", "C:a", "C:b"}, summary(ps))
	for _, p := range ps {
		assert.ErrorIs(t, p.Err, fsm.ErrUnhandled)
	}
}

func TestExhaustFindsConfigurationsReachableAfterTwoEvents(t *testing.T) {
	ps := Exhaust(chain(t), &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 0})
	assert.Contains(t, summary(ps), "C:a")
}

func TestExhaustLimitStops(t *testing.T) {
	ps := Exhaust(chain(t), &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 1})
	assert.Equal(t, []string{"A:b"}, summary(ps), "only A was explored")

	ps = Exhaust(chain(t), &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 2})
	assert.Equal(t, []string{"A:b", "B:a"}, summary(ps))
}

func TestExhaustIsDeterministic(t *testing.T) {
	first := summary(Exhaust(chain(t), &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 0}))
	for range 5 {
		assert.Equal(t, first, summary(Exhaust(chain(t), &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Limit: 0})))
	}
}

func TestExhaustReportsAmbiguity(t *testing.T) {
	yes := fsm.Guard[string, ev, *tctx]{Name: "yes", Fn: func(*tctx, ev, fsm.View[string]) bool { return true }}
	def, err := fsm.Define(&fsm.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []fsm.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: fsm.Composite, Initial: "A"}, {ID: "A", Parent: "Root"},
			{ID: "B", Parent: "Root"}, {ID: "C", Parent: "Root"},
		},
		Transitions: []fsm.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "a", When: yes, To: "B"}, {From: "A", On: "a", When: yes, To: "C"},
		},
	})
	require.NoError(t, err)
	ps := Exhaust(def, &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: []ev{"a"}, Limit: 0})
	require.Len(t, ps, 1)
	assert.ErrorIs(t, ps[0].Err, fsm.ErrAmbiguous)
}

func TestAssertExhaustiveFiltersWithAllow(t *testing.T) {
	f := &fakeTB{}
	assert.False(t, AssertExhaustive(f, chain(t), &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: abEvents}))
	assert.Len(t, f.errs, 4)
	assert.Contains(t, f.errs[0], "event b in [A]")

	f = &fakeTB{}
	assert.True(t, AssertExhaustive(f, chain(t), &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Allow: []func(Problem[string, ev]) bool{IsUnhandled[string, ev]}}))
	assert.Empty(t, f.errs)

	f = &fakeTB{}
	onlyC := func(p Problem[string, ev]) bool { return p.Snapshot.Leaves[0] == "C" }
	assert.False(t, AssertExhaustive(f, chain(t), &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: abEvents, Allow: []func(Problem[string, ev]) bool{onlyC}}))
	assert.Len(t, f.errs, 2)
}
