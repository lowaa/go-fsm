package charttest

import (
	"errors"
	"testing"

	"github.com/lowaa/go-statechart"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedAt(leaf string, n int) Seed[string, *tctx] {
	return Seed[string, *tctx]{Snapshot: &statechart.Snapshot[string]{Leaves: []string{leaf}}, Ctx: &tctx{N: n}}
}

// island is Root -> A, with Island -go-> Far that nothing from A reaches.
func island(t *testing.T) *tdef {
	t.Helper()
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{
		Root: "Root",
		States: []statechart.StateSpec[string, ev, *tctx, string]{
			{ID: "Root", Type: statechart.Composite, Initial: "A"},
			{ID: "A", Parent: "Root"}, {ID: "Island", Parent: "Root", Unused: true}, {ID: "Far", Parent: "Root", Unused: true},
		},
		Transitions: []statechart.TransitionSpec[string, string, ev, *tctx, string]{
			{From: "Island", On: "go", To: "Far"},
		},
	})
	require.NoError(t, err)
	return def
}

func TestExhaustSeedsReachWhatStartCannot(t *testing.T) {
	events := []ev{"go"}
	r := Exhaust(island(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: events})
	assert.Equal(t, []string{"A"}, r.Visited)

	r = Exhaust(island(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: events, From: []Seed[string, *tctx]{seedAt("Island", 0)},
	})
	assert.Equal(t, []string{"A", "Island", "Far"}, r.Visited, "Start's configuration goes first, then the seeds")
}

func TestExhaustSeedsWithoutNewCtxSkipStart(t *testing.T) {
	r := Exhaust(raising(t), &Exploration[string, ev, *tctx, string]{
		Start: ev("start"), Events: abEvents, From: []Seed[string, *tctx]{seedAt("A", 0)},
	})
	for _, p := range r.Problems {
		assert.NotErrorIs(t, p.Err, statechart.ErrLivelock, "Start would have looped")
	}
	assert.Equal(t, []string{"A"}, r.Visited)
}

func TestExhaustSeedEqualToStartIsExploredOnce(t *testing.T) {
	x := &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: abEvents}
	want := Exhaust(chain(t), x)

	x.From = []Seed[string, *tctx]{seedAt("A", 0), seedAt("A", 0)}
	got := Exhaust(chain(t), x)
	assert.Equal(t, summary(want), summary(got))
	assert.Equal(t, want.Visited, got.Visited)
}

func TestExhaustReportsABadSeed(t *testing.T) {
	bad := Seed[string, *tctx]{Snapshot: &statechart.Snapshot[string]{Leaves: []string{"Nowhere"}}, Ctx: &tctx{}}
	r := Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"a"}, From: []Seed[string, *tctx]{bad, seedAt("B", 0)},
	})
	var bads []Problem[string, ev]
	for _, p := range r.Problems {
		if p.Snapshot == bad.Snapshot {
			bads = append(bads, p)
		}
	}
	require.Len(t, bads, 1)
	assert.Equal(t, ev(""), bads[0].Event)
	assert.Error(t, bads[0].Err)
	assert.Contains(t, r.Visited, "B", "later seeds are still explored")
}

// notReaching is an invariant that fails when the counter is n.
func notReaching(n int) func(statechart.View[string], *tctx) error {
	return func(_ statechart.View[string], c *tctx) error {
		if c.N == n {
			return errBadCounter
		}
		return nil
	}
}

var errBadCounter = errors.New("bad counter")

func TestExhaustInvariantFailsOnAContextReachedAfterEvents(t *testing.T) {
	r := Exhaust(counting(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"tick", "done"},
		Key:       func(c *tctx) string { return string(rune('0' + c.N)) },
		Invariant: notReaching(2),
	})
	var inv []Problem[string, ev]
	for _, p := range r.Problems {
		if errors.Is(p.Err, ErrInvariant) {
			inv = append(inv, p)
		}
	}
	require.Len(t, inv, 2, "the tick that made N 2, and the done fired with it")
	assert.Equal(t, ev("tick"), inv[0].Event)
	assert.Equal(t, []string{"A"}, inv[0].Snapshot.Leaves)
	require.NotNil(t, inv[0].Reached)
	assert.Equal(t, []string{"A"}, inv[0].Reached.Leaves)
	assert.ErrorIs(t, inv[0].Err, errBadCounter)
	assert.False(t, IsUnhandled(inv[0]), "IsUnhandled must not hide it")
}

func TestExhaustInvariantIsCheckedOnSeenConfigurations(t *testing.T) {
	// Without a Key, A is explored once with N == 0, so the A that tick
	// reaches with N == 1 is not queued, but still violates.
	r := Exhaust(counting(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"tick"}, Invariant: notReaching(1),
	})
	require.NotEmpty(t, r.Problems)
	assert.ErrorIs(t, r.Problems[0].Err, ErrInvariant)
}

func TestExhaustInvariantIsCheckedOnStartAndSeeds(t *testing.T) {
	r := Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: func() *tctx { return &tctx{N: 7} }, Start: ev("start"),
		From:      []Seed[string, *tctx]{seedAt("B", 7), seedAt("C", 1)},
		Invariant: notReaching(7),
	})
	require.Len(t, r.Problems, 2)
	assert.Equal(t, ev("start"), r.Problems[0].Event)
	assert.Equal(t, []string{"A"}, r.Problems[0].Snapshot.Leaves)
	assert.Equal(t, ev(""), r.Problems[1].Event)
	assert.Equal(t, []string{"B"}, r.Problems[1].Snapshot.Leaves)
	for _, p := range r.Problems {
		assert.ErrorIs(t, p.Err, ErrInvariant)
		assert.ErrorIs(t, p.Err, errBadCounter)
	}
}

func TestExhaustInvariantSeesTheView(t *testing.T) {
	r := Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"a"},
		Invariant: func(v statechart.View[string], _ *tctx) error {
			if v.Is("B") {
				return errBadCounter
			}
			return nil
		},
	})
	require.NotEmpty(t, r.Problems)
	assert.ErrorIs(t, r.Problems[0].Err, ErrInvariant)
	assert.Equal(t, ev("a"), r.Problems[0].Event)
}

type microstepLog struct{ events []ev }

func (l *microstepLog) Microstep(m *statechart.Microstep[string, ev]) {
	l.events = append(l.events, m.Event)
}
func (l *microstepLog) Dropped(*statechart.Drop[string, ev]) {}

func TestExhaustObserverSeesMicrosteps(t *testing.T) {
	var log microstepLog
	Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"a"}, Observer: &log,
	})
	assert.Contains(t, log.events, ev("a"), "the fired event, on a restored machine")
}

func TestExhaustObserverSeesNothingFromRestore(t *testing.T) {
	var log microstepLog
	r := Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{
		From: []Seed[string, *tctx]{seedAt("B", 0)}, Observer: &log,
	})
	assert.Empty(t, r.Problems)
	assert.Equal(t, []string{"B"}, r.Visited)
	assert.Empty(t, log.events)
}

// A configuration that breaks the invariant is reported once, by what
// reached it, not again by each event that leaves it broken.
func TestExhaustReportsABrokenConfigurationOnce(t *testing.T) {
	r := Exhaust(counting(t), &Exploration[string, ev, *tctx, string]{
		From: []Seed[string, *tctx]{seedAt("A", 1)}, Events: []ev{"tick", "tick"},
		Invariant: func(_ statechart.View[string], c *tctx) error {
			if c.N >= 2 {
				return errBadCounter
			}
			return nil
		},
	})
	require.Len(t, r.Problems, 1)
	assert.Equal(t, ev("tick"), r.Problems[0].Event, "the first tick; the second reaches the same configuration")
	assert.Equal(t, []string{"A"}, r.Problems[0].Reached.Leaves)
}
