package statechart

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The cases a review found, each first written as a failing repro.

func TestReachabilityDoesntDependOnTransitionOrder(t *testing.T) {
	states := []tstate{comp("Root", "", "A"), leaf("A", "Root"), comp("C", "Root", "c1"), leaf("c1", "C"), leaf("c2", "C")}
	into := ttrans{From: "A", On: "a", To: "c2"} // marks C as an ancestor only
	whole := ttrans{From: "A", On: "b", To: "C"} // enters C by default: c1
	for name, order := range map[string][]ttrans{"descendant first": {into, whole}, "ancestor first": {whole, into}} {
		t.Run(name, func(t *testing.T) {
			_, err := Define(&tspec{Root: "Root", States: states, Transitions: order})
			require.NoError(t, err)
		})
	}
}

// conflictSpec is S{RA{A{Q{Q1{x, x2}, Q2{y}}}}, RC{c, c2}} and T. On e, x's
// transition beats A's, which would otherwise conflict with c's.
func conflictSpec(raFirst bool) *tspec {
	ra := []tstate{
		comp("RA", "S", "A"), comp("A", "RA", "Q"), par("Q", "A"),
		comp("Q1", "Q", "x"), leaf("x", "Q1"), leaf("x2", "Q1"), comp("Q2", "Q", "y"), leaf("y", "Q2"),
	}
	rc := []tstate{comp("RC", "S", "c"), leaf("c", "RC"), leaf("c2", "RC")}
	states := []tstate{comp("Root", "", "S"), par("S", "Root"), leaf("T", "Root")}
	if raFirst {
		states = append(append(states, ra...), rc...)
	} else {
		states = append(append(states, rc...), ra...)
	}
	return &tspec{Root: "Root", States: states, Transitions: []ttrans{
		{From: "A", On: "e", To: "T"},
		{From: "x", On: "e", To: "x2"},
		{From: "c", On: "e", To: "c2"},
		{From: "T", On: "back", To: "S"},
	}}
}

func TestConflictsDontDependOnRegionOrder(t *testing.T) {
	for _, raFirst := range []bool{true, false} {
		m := start(t, conflictSpec(raFirst))
		fire(t, m, "e")
		assert.ElementsMatch(t, []string{"x2", "y", "c2"}, m.Configuration(), "RA first: %v", raFirst)
	}
}

func TestAChoiceRouteBackToARegionIsRejected(t *testing.T) {
	s := regions()
	s.States = append(s.States, tstate{ID: "ch", Parent: "R1", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{{To: "R1"}}})
	s.Transitions = append(s.Transitions, ttrans{From: "R1", On: "e", To: "ch"})
	_, err := Define(s)
	require.ErrorIs(t, err, ErrInvalidSpec)
	assert.ErrorContains(t, err, "into region R1 from inside it")
}

func TestDefineStopsOnACycleOfParents(t *testing.T) {
	s := base()
	s.States = append(s.States,
		comp("C", "D", "D"), comp("D", "C", "C"), // C is a composite, so its history's Default is followed
		leaf("X", "Y"), comp("Y", "X", "X"),
		tstate{ID: "H", Parent: "C", Type: DeepHistory, Default: "X"},
	)
	done := make(chan error, 1)
	go func() { _, err := Define(s); done <- err }()
	select {
	case err := <-done:
		assert.ErrorContains(t, err, "cycle of parents")
	case <-time.After(10 * time.Second): // only a failure bound; Define returns at once
		t.Fatal("Define didn't return")
	}
}

func TestRestoreReportsTheSameBadRecordEachTime(t *testing.T) {
	s := held(DeepHistory, "")
	s.States = append(s.States, comp("Other", "Root", "o1"), leaf("o1", "Other"), tstate{ID: "OH", Parent: "Other", Type: ShallowHistory})
	s.Transitions = append(s.Transitions, ttrans{From: "Held", On: "other", To: "OH"})
	def := define(t, s)
	snap := &Snapshot[string]{Leaves: []string{"Held"}, History: map[string][]string{"Running": {"Held"}, "Other": {"Held"}}}
	_, first := def.Restore(&tctx{}, snap, nil)
	require.Error(t, first)
	for range 20 {
		_, err := def.Restore(&tctx{}, snap, nil)
		require.Equal(t, first.Error(), err.Error())
	}
}

func TestRestoreRejectsANilSnapshot(t *testing.T) {
	_, err := define(t, base()).Restore(&tctx{}, nil, nil)
	require.ErrorIs(t, err, ErrInvalidSnapshot)
}

func TestTransitionActionsRunInLeafOrder(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "Q"), par("Q", "Root"),
		comp("R1", "Q", "L1"), leaf("L1", "R1"), leaf("L1b", "R1"),
		comp("R2", "Q", "L2"), leaf("L2", "R2"),
	}, Transitions: []ttrans{
		{From: "Q", On: "e", Type: Internal, Do: []tact{logAct("Q")}}, // reached from L2
		{From: "L1", On: "e", To: "L1b", Do: []tact{logAct("L1")}},
	}}
	m := start(t, s)
	clearLog(m)
	fire(t, m, "e")
	assert.Equal(t, []string{"L1", "Q"}, m.Context().Log, "L1 comes before L2, whose candidate is Q's")
}

func TestStartAndFireShareTheChainLimit(t *testing.T) {
	loop := tact{Name: "loop", Fn: func(_ context.Context, c *tctx, _ ev, o tout) { c.N++; o.Raise(ev{kind: "loop"}) }}
	s := &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "A"), {ID: "A", Parent: "Root", Entry: []tact{{Name: "raise", Fn: raiseAct("loop").Fn}}},
	}, Transitions: []ttrans{{From: "A", On: "loop", Type: Internal, Do: []tact{loop}}}}
	m := define(t, s).New(&tctx{}, &Options[string, ev]{MaxChain: 3})
	_, err := m.Start(context.Background(), ev{kind: "start"})
	require.ErrorIs(t, err, ErrLivelock)
	assert.Equal(t, 3, m.Context().N, "3 raised events, as Fire allows")
}

func TestCanAnswersDuringFire(t *testing.T) {
	var m *tmach
	var could bool
	s := counter()
	s.Transitions[1].Do = []tact{{Name: "ask", Fn: func(context.Context, *tctx, ev, tout) { could = m.Can(ev{kind: "go"}) }}}
	m = start(t, s)
	fire(t, m, "tick")
	assert.True(t, could, "for the configuration before the microstep")
}
