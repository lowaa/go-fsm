package fsmtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-fsm"
)

// The Report doesn't depend on how many workers explore: each level's
// outcomes are merged in the order one goroutine would have found them.
func TestExhaustReportIsTheSameForAnyWorkers(t *testing.T) {
	ring, ringEvents := ringRegions(t, 3, 4)
	tests := map[string]struct {
		def *tdef
		x   func() *Exploration[string, ev, *tctx]
	}{
		"parallel regions": {ring, func() *Exploration[string, ev, *tctx] {
			return &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: append(ringEvents, "nope"), Reach: []string{"P", "R2"}}
		}},
		"context, invariant and seeds": {counting(t), func() *Exploration[string, ev, *tctx] {
			return &Exploration[string, ev, *tctx]{
				NewCtx: newCtx, Start: ev("start"), Events: []ev{"tick", "done", "nope"},
				Key:       func(c *tctx) string { return string(rune('0' + c.N)) },
				Invariant: notReaching(2),
				From:      []Seed[string, *tctx]{seedAt("A", 1), seedAt("Nowhere", 0)},
			}
		}},
		"a limit": {ring, func() *Exploration[string, ev, *tctx] {
			return &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: ringEvents, Limit: 7}
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			x := tc.x()
			x.Workers = 1
			want := Exhaust(tc.def, x)
			require.NotEmpty(t, want.Visited)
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
	r := Exhaust(def, &Exploration[string, ev, *tctx]{NewCtx: newCtx, Start: ev("start"), Events: events, Observer: obs, Workers: 8})
	assert.Empty(t, r.Problems)
	assert.Equal(t, 1+64*3, obs.microsteps, "Start, and each event in each of the 64 configurations")
}

// countingObserver isn't safe for concurrent use on its own: under -race, the
// test shows Exhaust serialises its calls.
type countingObserver struct{ microsteps int }

func (o *countingObserver) Microstep(ev, []string, *fsm.Snapshot[string], *fsm.Snapshot[string]) {
	o.microsteps++
}
func (o *countingObserver) Dropped(ev, bool) {}

// Key, EventsFor and Invariant are called on the calling goroutine, so they
// needn't be safe for concurrent use either.
func TestExhaustCallbacksAreNotConcurrent(t *testing.T) {
	def, events := ringRegions(t, 3, 4)
	var calls int // unguarded: -race fails the test if two goroutines touch it
	r := Exhaust(def, &Exploration[string, ev, *tctx]{
		NewCtx: newCtx, Start: ev("start"), Events: events, Workers: 8,
		Key:       func(*tctx) string { calls++; return "" },
		EventsFor: func(*tctx) []ev { calls++; return nil },
		Invariant: func(fsm.View[string], *tctx) error {
			calls++
			return nil
		},
	})
	assert.Empty(t, r.Problems)
	assert.Positive(t, calls)
}
