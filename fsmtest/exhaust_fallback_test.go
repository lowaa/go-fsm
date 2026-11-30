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
// (b1, b2), and Out beside P. Root has a fallback for each event. b1's entry
// raises the kick events, so Start's chain takes the fallback with "go", and
// then fails with "nobody", which nothing handles.
func fallbackDef(t *testing.T, kick ...ev) *tdef {
	t.Helper()
	nop := []tact{{Name: "nop", Fn: func(context.Context, *tctx, ev, fsm.Out[string, ev, string]) {}}}
	var b1Entry []tact
	if len(kick) > 0 {
		b1Entry = []tact{{Name: "kick", Fn: func(_ context.Context, _ *tctx, _ ev, o fsm.Out[string, ev, string]) {
			for _, k := range kick {
				o.Raise(k)
			}
		}}}
	}
	def, err := fsm.Define(&fsm.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []fsm.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: fsm.Composite, Initial: "P"},
			{ID: "P", Parent: "Root", Type: fsm.Parallel},
			{ID: "R1", Parent: "P", Type: fsm.Composite, Initial: "a1"},
			{ID: "a1", Parent: "R1"}, {ID: "a2", Parent: "R1"},
			{ID: "R2", Parent: "P", Type: fsm.Composite, Initial: "b1"},
			{ID: "b1", Parent: "R2", Entry: b1Entry}, {ID: "b2", Parent: "R2"},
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
			// The same, then a raised event nothing handles.
			{Name: "boom", From: "a1", On: "boom", Type: fsm.Internal, Do: []tact{{Name: "raise", Fn: func(_ context.Context, _ *tctx, _ ev, o fsm.Out[string, ev, string]) { o.Raise("nobody") }}}},
			{Name: "refuse boom", From: "Root", On: "boom", Type: fsm.Internal, Do: nop},
			// Doubles the configurations the traps above are found in.
			{From: "b1", On: "flip", To: "b2"}, {From: "b2", On: "flip", To: "b1"},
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

var fallbackEvents = []ev{"go", "again", "twice", "fine", "drop", "leave", "flip"}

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
	r := Exhaust(fallbackDef(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: fallbackEvents, Workers: 1})
	got := fallbackProblems(r)
	require.Len(t, got, 3, "go, again and twice in a1, once each though found in b1 and b2: %v", got)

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
	for name, kick := range map[string][]ev{"that succeeds": {"go"}, "that then fails": {"go", "nobody"}} {
		t.Run(name, func(t *testing.T) {
			r := Exhaust(fallbackDef(t, kick...), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Workers: 1})
			got := fallbackProblems(r)
			require.Len(t, got, 1)
			assert.Equal(t, ev("start"), got[0].Event)
			assert.Equal(t, -1, got[0].Seed)
			assert.Equal(t, []string{"a2", "b1"}, got[0].Snapshot.Leaves, "Start's is placed where it reached")
			assert.Equal(t, []string{"a2", "b1"}, got[0].Reached.Leaves)
			if len(kick) > 1 {
				require.Len(t, r.Problems, 2)
				assert.Equal(t, StartFailed, r.Problems[1].Kind, "after the fallback, which came first")
			}
		})
	}
}

// A fallback a microstep took stands when a later one fails, and an Allow
// that accepts the failure doesn't hide it.
func TestExhaustReportsAFallbackBeforeAFailure(t *testing.T) {
	x := &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"boom"}, Workers: 1,
		Allow: []func(Problem[string, ev]) bool{IsUnhandled[string, ev]},
	}
	r := Exhaust(fallbackDef(t), x)
	require.NotEmpty(t, r.Problems)
	p := r.Problems[0]
	assert.Equal(t, Fallback, p.Kind)
	assert.Equal(t, ev("boom"), p.Event)
	assert.ErrorContains(t, p.Err, "refuse boom, from Root, ran beside boom, from a1")
	assert.Equal(t, []string{"a1", "b1"}, p.Reached.Leaves, "where the failed Fire left it")
	assert.Equal(t, Fired, r.Problems[1].Kind)
	assert.ErrorIs(t, r.Problems[1].Err, fsm.ErrUnhandled)

	f := &fakeTB{}
	assert.False(t, AssertExhaustive(f, fallbackDef(t), x))
	assert.Contains(t, f.all(), "refuse boom")
}

func TestAssertExhaustiveFailsOnAFallbackUnlessAllowed(t *testing.T) {
	x := func(allow ...func(Problem[string, ev]) bool) *Exploration[string, ev, *tctx, string] {
		return &Exploration[string, ev, *tctx, string]{
			NewCtx: newCtx, Start: ev("start"), Events: []ev{"go"},
			Allow: append(allow, IsUnhandled[string, ev]),
		}
	}
	f := &fakeTB{}
	assert.False(t, AssertExhaustive(f, fallbackDef(t), x()))
	assert.Contains(t, f.all(), "event go in [a1 b1], reaching [a2 b1]: fsmtest: a transition above a parallel state ran beside a region's own")

	isFallback := func(p Problem[string, ev]) bool { return errors.Is(p.Err, ErrFallback) }
	assert.True(t, AssertExhaustive(&fakeTB{}, fallbackDef(t), x(isFallback)))
}

// The check doesn't take the owner's Observer's place.
func TestExhaustFallbackCheckKeepsTheObserver(t *testing.T) {
	obs := &countingObserver{}
	r := Exhaust(fallbackDef(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"go"}, Observer: obs, Workers: 1,
	})
	assert.Len(t, fallbackProblems(r), 1)
	assert.Equal(t, 3, obs.microsteps, "Start's, and go's from a1 and from a2")
}
