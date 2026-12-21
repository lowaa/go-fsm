package charttest

import (
	"errors"
	"testing"

	"github.com/lowaa/go-statechart"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each problem says what kind it is and which seed's exploration found it,
// so a test tells a bad seed from a fault on Start's path.
func TestProblemsSayTheirKindAndSeed(t *testing.T) {
	r := Exhaust(island(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"go"},
		From: []Seed[string, *tctx]{
			{Snapshot: &statechart.Snapshot[string]{Leaves: []string{"Nowhere"}}, Ctx: &tctx{}},
			{Snapshot: &statechart.Snapshot[string]{Leaves: []string{"Island"}}, Ctx: &tctx{}},
		},
		Invariant: func(v statechart.View[string], _ *tctx) error {
			if v.Is("Far") {
				return errors.New("far")
			}
			return nil
		},
		Step: func(s *tstep) error {
			if s.Start {
				return errors.New("no starting")
			}
			return nil
		},
	})
	type got struct {
		kind  ProblemKind
		at    []string
		event ev
		seed  int
	}
	var ps []got
	for _, p := range r.Problems {
		var at []string
		if p.Snapshot != nil {
			at = p.Snapshot.Leaves
		}
		ps = append(ps, got{p.Kind, at, p.Event, p.Seed})
	}
	assert.Equal(t, []got{
		{StepFailed, []string{"A"}, "start", -1}, // at the configuration Start reached
		{SeedFailed, []string{"Nowhere"}, "", 0},
		{Fired, []string{"A"}, "go", -1},         // unhandled, on Start's path
		{Invariant, []string{"Island"}, "go", 1}, // reaching Far, from the second seed
		{Fired, []string{"Far"}, "go", 1},
	}, ps)
	for k, name := range map[ProblemKind]string{Fired: "fired", StartFailed: "start failed", SeedFailed: "seed failed", Invariant: "invariant", StepFailed: "step failed", 9: "ProblemKind(9)"} {
		assert.Equal(t, name, k.String())
	}
}

func TestStartFailedIsAKind(t *testing.T) {
	r := Exhaust(raising(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start")})
	require.Len(t, r.Problems, 1)
	assert.Equal(t, StartFailed, r.Problems[0].Kind)
	assert.Equal(t, -1, r.Problems[0].Seed)
}

// IsCheckFailure accepts what the owner's own checks raised, and nothing
// the engine did.
func TestIsCheckFailure(t *testing.T) {
	is := func(err error) bool { return IsCheckFailure(Problem[string, ev]{Err: err}) }
	assert.True(t, is(ErrInvariant))
	assert.True(t, is(ErrStep))
	assert.True(t, is(statechart.ErrCommit))
	assert.False(t, is(statechart.ErrUnhandled))
	assert.False(t, is(errors.New("other")))
}

// A Step's context is a copy: changing it changes nothing the exploration
// goes on with.
func TestAStepsContextIsACopy(t *testing.T) {
	var after []int
	Exhaust(counting(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"tick"},
		Key:  func(c *tctx) string { return string(rune('0' + c.N)) },
		Step: func(s *tstep) error { s.Ctx.N = 99; return nil },
		// The next level's contexts are the queued ones: a change that leaked
		// shows here.
		EventsFor: func(c *tctx) []ev {
			after = append(after, c.N)
			return nil
		},
	})
	assert.Equal(t, []int{0, 1, 2}, after)
}

func TestUnvisited(t *testing.T) {
	r := Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: []ev{"a"}})
	assert.Equal(t, []string{"C"}, r.Unvisited([]string{"A", "C", "B"}))
	assert.Empty(t, r.Unvisited([]string{"A", "B"}))
}

// An exploration with nothing to start from says so at once.
func TestAnExplorationNeedsAStart(t *testing.T) {
	assert.PanicsWithValue(t, "charttest: an Exploration needs NewCtx, to start from Start, or seeds in From", func() {
		Exhaust(chain(t), &Exploration[string, ev, *tctx, string]{Events: abEvents})
	})
}

// AssertExhaustive names the configuration a broken rule was reached in.
func TestAssertExhaustiveNamesWhatWasReached(t *testing.T) {
	f := &fakeTB{}
	AssertExhaustive(f, chain(t), &Exploration[string, ev, *tctx, string]{
		NewCtx: newCtx, Start: ev("start"), Events: []ev{"a"},
		Invariant: func(v statechart.View[string], _ *tctx) error {
			if v.Is("B") {
				return errors.New("in B")
			}
			return nil
		},
		Allow: []func(Problem[string, ev]) bool{IsUnhandled[string, ev]},
	})
	assert.Equal(t, []string{"event a in [A], reaching [B]: charttest: invariant failed: in B"}, f.errs)
}
