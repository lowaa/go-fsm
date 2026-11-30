package fsmtest

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-fsm"
)

// fallbackDef is Root over a parallel P, with regions R1 (a1, a2) and R2
// (b1), and Out beside P. Root has a fallback for each event. With kick, b1's
// entry raises "go", so Start's chain takes the fallback too.
func fallbackDef(t *testing.T, kick bool) *tdef {
	t.Helper()
	nop := []tact{{Name: "nop", Fn: func(context.Context, *tctx, ev, fsm.Out[string, ev, string]) {}}}
	var b1Entry []tact
	if kick {
		b1Entry = []tact{{Name: "kick", Fn: func(_ context.Context, _ *tctx, _ ev, o fsm.Out[string, ev, string]) { o.Raise("go") }}}
	}
	def, err := fsm.Define(&fsm.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []fsm.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: fsm.Composite, Initial: "P"},
			{ID: "P", Parent: "Root", Type: fsm.Parallel},
			{ID: "R1", Parent: "P", Type: fsm.Composite, Initial: "a1"},
			{ID: "a1", Parent: "R1"}, {ID: "a2", Parent: "R1"},
			{ID: "R2", Parent: "P", Type: fsm.Composite, Initial: "b1"},
			{ID: "b1", Parent: "R2", Entry: b1Entry},
			{ID: "Out", Parent: "Root"},
		},
		Transitions: []fsm.TransitionSpec[string, string, ev, *tctx, string]{
			// R1 handles go in a1, and R2 doesn't: Root's refusal runs from b1.
			{Name: "on", From: "a1", On: "go", To: "a2"},
			{Name: "refuse", From: "Root", On: "go", Type: fsm.Internal, Do: nop},
			// The same, landing where it started, a configuration already seen.
			{Name: "again", From: "a1", On: "again", Type: fsm.Internal, Do: nop},
			{Name: "refuse again", From: "Root", On: "again", Type: fsm.Internal, Do: nop},
			// Two microsteps take a fallback: the first is the one reported.
			{Name: "twice", From: "a1", On: "twice", Type: fsm.Internal, Do: []tact{{Name: "raise", Fn: func(_ context.Context, _ *tctx, _ ev, o fsm.Out[string, ev, string]) { o.Raise("again") }}}},
			{Name: "refuse twice", From: "Root", On: "twice", Type: fsm.Internal, Do: nop},
			// R2 ignores it, so its search stops before Root.
			{From: "a1", On: "fine", Type: fsm.Internal, Do: nop},
			{From: "R2", On: "fine", Type: fsm.Ignore},
			{From: "Root", On: "fine", Type: fsm.Internal, Do: nop},
			// A fallback that drops the event takes no transition.
			{From: "a1", On: "drop", Type: fsm.Internal, Do: nop},
			{From: "Root", On: "drop", Type: fsm.Ignore},
			// Both exit something, so the outer one loses to the inner.
			{From: "a1", On: "leave", To: "a2"},
			{From: "Root", On: "leave", To: "Out"},
		},
	})
	require.NoError(t, err)
	return def
}

var fallbackEvents = []ev{"go", "again", "twice", "fine", "drop", "leave"}

func fallbackProblems(r *Report[string, ev]) []Problem[string, ev] {
	var out []Problem[string, ev]
	for _, p := range r.Problems {
		if p.Kind == Fallback {
			out = append(out, p)
		}
	}
	return out
}

func TestExhaustReportsAFallbackBesideARegionsTransition(t *testing.T) {
	r := Exhaust(fallbackDef(t, false), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: fallbackEvents, Workers: 1})
	got := fallbackProblems(r)
	require.Len(t, got, 3, "go, again and twice in a1, and nothing else: %v", got)

	goP := got[0]
	assert.Equal(t, ev("go"), goP.Event)
	assert.Equal(t, []string{"a1", "b1"}, goP.Snapshot.Leaves)
	assert.Equal(t, []string{"a2", "b1"}, goP.Reached.Leaves)
	assert.Equal(t, -1, goP.Seed)
	assert.Equal(t, "fallback", goP.Kind.String())
	require.ErrorIs(t, goP.Err, ErrFallback)
	assert.ErrorContains(t, goP.Err, "refuse, from Root, ran beside on, from a1")

	// Reached a configuration already seen: the problem is in the step.
	assert.Equal(t, ev("again"), got[1].Event)
	assert.Equal(t, []string{"a1", "b1"}, got[1].Reached.Leaves)

	assert.Equal(t, ev("twice"), got[2].Event)
	assert.ErrorContains(t, got[2].Err, "refuse twice, from Root, ran beside twice, from a1")
}

func TestExhaustReportsAFallbackInStartsChain(t *testing.T) {
	r := Exhaust(fallbackDef(t, true), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Workers: 1})
	got := fallbackProblems(r)
	require.Len(t, got, 1)
	assert.Equal(t, ev("start"), got[0].Event)
	assert.Equal(t, -1, got[0].Seed)
	assert.Equal(t, []string{"a2", "b1"}, got[0].Snapshot.Leaves, "Start's is placed where it reached")
	assert.Equal(t, []string{"a2", "b1"}, got[0].Reached.Leaves)
}

func TestAssertExhaustiveFailsOnAFallbackUnlessAllowed(t *testing.T) {
	x := func(allow ...func(Problem[string, ev]) bool) *Exploration[string, ev, *tctx, string] {
		return &Exploration[string, ev, *tctx, string]{
			NewCtx: newCtx, Start: ev("start"), Events: []ev{"go"},
			Allow: append(allow, IsUnhandled[string, ev]),
		}
	}
	f := &fakeTB{}
	assert.False(t, AssertExhaustive(f, fallbackDef(t, false), x()))
	assert.Contains(t, f.all(), "event go in [a1 b1], reaching [a2 b1]: fsmtest: a transition above a parallel state ran beside a region's own")

	isFallback := func(p Problem[string, ev]) bool { return errors.Is(p.Err, ErrFallback) }
	assert.True(t, AssertExhaustive(&fakeTB{}, fallbackDef(t, false), x(isFallback)))
}

// The check doesn't take the owner's Observer's place.
func TestExhaustFallbackCheckKeepsTheObserver(t *testing.T) {
	obs := &countingObserver{}
	r := Exhaust(fallbackDef(t, false), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"go"}, Observer: obs, Workers: 1,
	})
	assert.Len(t, fallbackProblems(r), 1)
	assert.Equal(t, 3, obs.microsteps, "Start's, and go's from a1 and from a2")
}
