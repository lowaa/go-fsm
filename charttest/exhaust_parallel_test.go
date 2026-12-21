package charttest

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

// The Report doesn't depend on how many workers explore: each level's
// outcomes are merged in the order one goroutine would have found them.
func TestExhaustReportIsTheSameForAnyWorkers(t *testing.T) {
	ring, ringEvents := ringRegions(t, 3, 4)
	tests := map[string]struct {
		def *tdef
		x   func() *Exploration[string, ev, *tctx, string]
	}{
		"parallel regions": {ring, func() *Exploration[string, ev, *tctx, string] {
			return &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: append(ringEvents, "nope"), Reach: []string{"P", "R2"}}
		}},
		"context, invariant and seeds": {counting(t), func() *Exploration[string, ev, *tctx, string] {
			return &Exploration[string, ev, *tctx, string]{
				NewCtx: newCtx, Start: ev("start"), Events: []ev{"tick", "done", "nope"},
				Key:       func(c *tctx) string { return string(rune('0' + c.N)) },
				Invariant: notReaching(2),
				From:      []Seed[string, *tctx]{seedAt("A", 1), seedAt("Nowhere", 0)},
			}
		}},
		"steps and a refusing hook": {ring, func() *Exploration[string, ev, *tctx, string] {
			return &Exploration[string, ev, *tctx, string]{
				NewCtx: newCtx, Start: ev("start"), Events: ringEvents,
				// Each decides from its own step or commit only, as the docs ask.
				Step: func(s *Step[string, ev, *tctx, string]) error {
					if s.To.Is("s0_2") {
						return errors.New("no s0_2")
					}
					return nil
				},
				OnCommit: func(_ context.Context, c *statechart.Commit[string, ev, *tctx]) error {
					if slices.Contains(c.To.Leaves, "s1_3") {
						return errors.New("no s1_3")
					}
					return nil
				},
			}
		}},
		"fallbacks": {fallbackDef(t, "go"), func() *Exploration[string, ev, *tctx, string] {
			return &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: fallbackEvents}
		}},
		"a limit": {ring, func() *Exploration[string, ev, *tctx, string] {
			return &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: ringEvents, Limit: 7}
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			x := tc.x()
			x.Workers = 1
			want := Exhaust(tc.def, x)
			require.NotEmpty(t, want.Visited)
			if x.Step != nil {
				require.NotEmpty(t, want.Problems, "the case has problems to put in order")
			}
			for _, workers := range []int{2, 3, 8, 0} {
				for range 5 {
					x := tc.x()
					x.Workers = workers
					assert.Equal(t, want, Exhaust(tc.def, x), "workers %d", workers)
				}
			}
		})
	}
}

// The workers' machines share the Observer, one call at a time.
func TestExhaustObserverWithWorkers(t *testing.T) {
	def, events := ringRegions(t, 3, 4)
	obs := &countingObserver{}
	r := Exhaust(def, &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: events, Observer: obs, Workers: 8})
	assert.Empty(t, r.Problems)
	assert.Equal(t, 1+64*3, obs.microsteps, "Start, and each event in each of the 64 configurations")
}

// countingObserver isn't safe for concurrent use on its own: under -race, the
// test shows Exhaust serialises its calls.
type countingObserver struct{ microsteps int }

func (o *countingObserver) Microstep(*statechart.Microstep[string, ev]) {
	o.microsteps++
}
func (o *countingObserver) Dropped(*statechart.Drop[string, ev]) {}

// Key, EventsFor and Invariant are called on the calling goroutine, so they
// needn't be safe for concurrent use either.
func TestExhaustCallbacksAreNotConcurrent(t *testing.T) {
	def, events := ringRegions(t, 3, 4)
	var calls int // unguarded: -race fails the test if two goroutines touch it
	r := Exhaust(def, &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: events, Workers: 8,
		Key:       func(*tctx) string { calls++; return "" },
		EventsFor: func(*tctx) []ev { calls++; return nil },
		Invariant: func(statechart.View[string], *tctx) error {
			calls++
			return nil
		},
	})
	assert.Empty(t, r.Problems)
	assert.Positive(t, calls)
}

// panicky has two configurations in one level, B and C, whose boom action
// calls fail: more than one, so the workers run them.
func panicky(t *testing.T, fail func()) *tdef {
	t.Helper()
	boom := []statechart.Action[string, ev, *tctx, string]{{
		Name: "boom", Fn: func(context.Context, *tctx, ev, statechart.Out[string, ev, string]) { fail() },
	}}
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"},
			{ID: "A", Parent: "Root"}, {ID: "B", Parent: "Root"}, {ID: "C", Parent: "Root"},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "A", On: "go", To: "B"},
			{From: "A", On: "go2", To: "C"},
			{From: "A", On: "boom", Type: statechart.Ignore},
			{From: "B", On: "boom", Type: statechart.Internal, Do: boom},
			{From: "C", On: "boom", Type: statechart.Internal, Do: boom},
		},
	})
	require.NoError(t, err)
	return def
}

// A panic in an action reaches Exhaust's caller, as it would with one worker,
// so recover and assert.Panics still work.
func TestExhaustPassesOnAWorkersPanic(t *testing.T) {
	for _, workers := range []int{1, 8} {
		def := panicky(t, func() { panic("boom") })
		assert.PanicsWithValue(t, "boom", func() {
			Exhaust(def, &Exploration[string, ev, *tctx, string]{
				NewCtx: newCtx, Start: ev("start"), Events: []ev{"go", "go2", "boom"}, Workers: workers,
			})
		}, "workers %d", workers)
	}
}

// t.FailNow in an action ends Exhaust on the caller's goroutine, so the test
// fails cleanly instead of carrying on with a half-explored configuration.
func TestExhaustPassesOnAWorkersGoexit(t *testing.T) {
	for _, workers := range []int{1, 8} {
		returned := make(chan bool, 1)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			def := panicky(t, runtime.Goexit)
			Exhaust(def, &Exploration[string, ev, *tctx, string]{
				NewCtx: newCtx, Start: ev("start"), Events: []ev{"go", "go2", "boom"}, Workers: workers,
			})
			returned <- true
		}()
		<-ended
		assert.Empty(t, returned, "workers %d: Exhaust returned after the Goexit", workers)
	}
}
