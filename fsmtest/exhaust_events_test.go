package fsmtest

import (
	"context"
	"strconv"
	"testing"

	"github.com/lowaa/go-fsm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// numbered is an event whose number must match the context's counter to
// count, as an attempt number or a timer generation must.
type numbered struct {
	kind string
	n    int
}

func (e numbered) Kind() string { return e.kind }

type (
	nspec  = fsm.Spec[string, string, numbered, *tctx, string]
	nstate = fsm.StateSpec[string, numbered, *tctx, string]
	ntrans = fsm.TransitionSpec[string, string, numbered, *tctx, string]
	nguard = fsm.Guard[string, numbered, *tctx]
	nact   = fsm.Action[string, numbered, *tctx, string]
)

// ticking is Root{A, B}: a tick numbered like the counter advances it, up
// to 3, any other tick is stale, and done leads to B once the counter reaches 3.
func ticking(t *testing.T) *fsm.Definition[string, string, numbered, *tctx, string] {
	t.Helper()
	current := nguard{Name: "tick is current", Fn: func(c *tctx, e numbered, _ fsm.View[string]) bool { return e.n == c.N && c.N < 3 }}
	three := nguard{Name: "counted to 3", Fn: func(c *tctx, _ numbered, _ fsm.View[string]) bool { return c.N == 3 }}
	inc := nact{Name: "count", Fn: func(_ context.Context, c *tctx, _ numbered, _ fsm.Out[string, numbered, string]) { c.N++ }}
	def, err := fsm.Define(&nspec{Root: "Root", States: []nstate{
		{ID: "Root", Type: fsm.Composite, Initial: "A"}, {ID: "A", Parent: "Root"}, {ID: "B", Parent: "Root"},
	}, Transitions: []ntrans{
		{From: "A", On: "tick", When: current, Type: fsm.Internal, Do: []nact{inc}},
		{From: "A", On: "tick", Else: true, Type: fsm.Ignore},
		{From: "A", On: "done", When: three, To: "B"},
		{From: "A", On: "done", Else: true, Type: fsm.Ignore},
		{From: "B", On: "tick", Type: fsm.Ignore},
		{From: "B", On: "done", Type: fsm.Ignore},
	}})
	require.NoError(t, err)
	return def
}

func TestEventsForDerivesEventsFromTheContext(t *testing.T) {
	byCount := func(c *tctx) string { return strconv.Itoa(c.N) }
	fixed := &Exploration[string, numbered, *tctx, string]{
		NewCtx: newCtx, Key: byCount, Start: numbered{kind: "start"}, Limit: 50,
		Events: []numbered{{kind: "tick", n: 0}, {kind: "done"}},
	}
	assert.NotContains(t, Exhaust(ticking(t), fixed).Visited, "B", "a fixed tick goes stale after the first")

	derived := *fixed
	derived.Events = []numbered{{kind: "done"}}
	derived.EventsFor = func(c *tctx) []numbered {
		return []numbered{{kind: "tick", n: c.N}, {kind: "tick", n: c.N - 1}} // current and stale
	}
	derived.Reach = []string{"A", "B"}
	f := &fakeTB{}
	assert.True(t, AssertExhaustive(f, ticking(t), &derived), f.all())
}
