package statechart

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStartEntersTheInitialConfiguration(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{
		logged(comp("Root", "", "A")), logged(comp("A", "Root", "A1")), logged(leaf("A1", "A")), leaf("A2", "A"),
	}, Transitions: []ttrans{{From: "A1", On: "go", To: "A2"}}}
	m := start(t, s)
	assert.Equal(t, []string{"A1"}, m.Configuration())
	assert.True(t, m.Is("A"))
	assert.True(t, m.Is("Root"))
	assert.False(t, m.Is("A2"))
	assert.Equal(t, []string{"entry:Root", "entry:A", "entry:A1"}, m.Context().Log)
}

func TestStartErrors(t *testing.T) {
	m := define(t, base()).New(&tctx{}, nil)
	_, err := m.Fire(context.Background(), ev{kind: "go"})
	require.ErrorIs(t, err, ErrNotStarted)

	m.OnCommit(func(context.Context, *Commit[string, ev, *tctx]) error { return errors.New("disk full") })
	_, err = m.Start(context.Background(), ev{kind: "start"})
	require.ErrorIs(t, err, ErrCommit)
	assert.Empty(t, m.Configuration(), "a failed initial commit starts nothing")

	m.OnCommit(nil)
	_, err = m.Start(context.Background(), ev{kind: "start"})
	require.NoError(t, err, "Start may be called again")
	_, err = m.Start(context.Background(), ev{kind: "start"})
	require.ErrorIs(t, err, ErrStarted)
}

func TestTransitionsBubbleAndTheInnerStateWins(t *testing.T) {
	s := base()
	s.Transitions = append(s.Transitions,
		ttrans{From: "A", On: "out", To: "B"},      // shared by A's children
		ttrans{From: "A2", On: "out", To: "A1"},    // A2 overrides it
		ttrans{From: "Root", On: "reset", To: "A"}, // from anywhere
	)
	m := start(t, s)
	fire(t, m, "out")
	assert.Equal(t, []string{"B"}, m.Configuration(), "A1 has no handler, so A's applies")

	fire(t, m, "reset")
	fire(t, m, "go")
	fire(t, m, "out")
	assert.Equal(t, []string{"A1"}, m.Configuration(), "A2's own transition overrides A's")
}

func TestGuards(t *testing.T) {
	s := base()
	s.Transitions[0].When = when(1)
	s.Transitions = append(s.Transitions,
		ttrans{From: "A1", On: "go", When: when(2), To: "B"},
		ttrans{From: "A1", On: "go", Else: true, Type: Ignore},
		ttrans{From: "A", On: "two", When: when(1), To: "B"},
		ttrans{From: "A", On: "two", When: tguard{Name: "always", Fn: func(*tctx, ev, View[string]) bool { return true }}, To: "B"},
	)
	m := start(t, s)

	_, err := m.Fire(context.Background(), ev{kind: "go", n: 0})
	require.NoError(t, err, "no guard passes, so the Else, an ignore, handles it")
	assert.Equal(t, []string{"A1"}, m.Configuration())

	_, err = m.Fire(context.Background(), ev{kind: "two", n: 1})
	require.ErrorIs(t, err, ErrAmbiguous, "two guards passing is a modelling error")

	_, err = m.Fire(context.Background(), ev{kind: "go", n: 2})
	require.NoError(t, err)
	assert.Equal(t, []string{"B"}, m.Configuration())
}

func TestAGuardThatFailsGoesOnUpTheAncestors(t *testing.T) {
	s := base()
	s.Transitions = append(s.Transitions,
		ttrans{From: "A1", On: "up", When: when(1), To: "A2"},
		ttrans{From: "A", On: "up", To: "B"},
	)
	m := start(t, s)
	_, err := m.Fire(context.Background(), ev{kind: "up", n: 0})
	require.NoError(t, err)
	assert.Equal(t, []string{"B"}, m.Configuration())
}

func TestIgnoreStopsTheSearch(t *testing.T) {
	s := base()
	s.Transitions = append(s.Transitions,
		ttrans{From: "A1", On: "crash", Type: Ignore},
		ttrans{From: "A", On: "crash", To: "B"},
	)
	m := start(t, s)
	fire(t, m, "crash")
	assert.Equal(t, []string{"A1"}, m.Configuration(), "A1 drops it, though A handles it")
}

func TestUnhandled(t *testing.T) {
	m := start(t, base())
	res, err := m.Fire(context.Background(), ev{kind: "nobody"})
	require.ErrorIs(t, err, ErrUnhandled)
	assert.Equal(t, []ev{{kind: "nobody"}}, res.Unprocessed)
	assert.Equal(t, []string{"A1"}, m.Configuration())
}

func TestExitTransitionAndEntryOrder(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "A"),
		logged(comp("A", "Root", "A1")), logged(comp("A1", "A", "a")), logged(leaf("a", "A1")),
		logged(comp("B", "Root", "B1")), logged(comp("B1", "B", "b")), logged(leaf("b", "B1")),
	}, Transitions: []ttrans{
		{From: "a", On: "go", To: "B", Do: []tact{logAct("do")}},
		{From: "b", On: "back", To: "A"},
	}}
	m := start(t, s)
	clearLog(m)
	fire(t, m, "go")
	assert.Equal(t, []string{
		"exit:a", "exit:A1", "exit:A", "do", "entry:B", "entry:B1", "entry:b",
	}, m.Context().Log)
}

func TestLocalTransitionsDontExitTheirSource(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "A"),
		logged(comp("A", "Root", "A1")), logged(leaf("A1", "A")), logged(leaf("A2", "A")),
	}, Transitions: []ttrans{
		{From: "A", On: "local", To: "A2"},
		{From: "A2", On: "up", To: "A"},
		{From: "A1", On: "restart", Type: Reenter},
		{From: "A", On: "reenter", Type: Reenter, To: "A2"},
	}}
	m := start(t, s)

	clearLog(m)
	fire(t, m, "local")
	assert.Equal(t, []string{"exit:A1", "entry:A2"}, m.Context().Log, "A's own exit and entry don't run")

	clearLog(m)
	fire(t, m, "up")
	assert.Equal(t, []string{"exit:A2", "exit:A", "entry:A", "entry:A1"}, m.Context().Log, "an ancestor target is exited and re-entered")

	clearLog(m)
	fire(t, m, "restart")
	assert.Equal(t, []string{"exit:A1", "entry:A1"}, m.Context().Log)

	clearLog(m)
	fire(t, m, "reenter")
	assert.Equal(t, []string{"exit:A1", "exit:A", "entry:A", "entry:A2"}, m.Context().Log, "reenter with To restarts its source")
}

// The root is state 0, the one index a "no target" check (-1) could be
// confused with: a transition to it is still one to an ancestor, which exits
// and re-enters it.
func TestATransitionToTheRootReentersIt(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{
		logged(comp("Root", "", "A")), logged(leaf("A", "Root")), logged(leaf("B", "Root")),
	}, Transitions: []ttrans{
		{From: "A", On: "go", To: "B"},
		{From: "B", On: "reset", To: "Root"},
	}}
	m := start(t, s)
	fire(t, m, "go")
	clearLog(m)
	fire(t, m, "reset")
	assert.Equal(t, []string{"A"}, m.Configuration())
	assert.Equal(t, []string{"exit:B", "exit:Root", "entry:Root", "entry:A"}, m.Context().Log)
}

func TestInternalTransitionsRunOnlyTheirActions(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "A"), logged(leaf("A", "Root")),
	}, Transitions: []ttrans{
		{From: "A", On: "poke", Type: Internal, Do: []tact{incAct()}, Emit: []string{"poked"}},
	}}
	m := start(t, s)
	clearLog(m)
	res := fire(t, m, "poke")
	assert.Empty(t, m.Context().Log)
	assert.Equal(t, 1, m.Context().N)
	assert.Equal(t, []string{"poked"}, res.Effects)
}

func TestParallelRegionsMoveTogether(t *testing.T) {
	m := start(t, regions())
	assert.Equal(t, []string{"x1", "x2"}, m.Configuration())
	fire(t, m, "a")
	assert.Equal(t, []string{"y1", "y2"}, m.Configuration(), "both regions handle a")
	fire(t, m, "leave")
	assert.Equal(t, []string{"Out"}, m.Configuration())
	fire(t, m, "back")
	assert.Equal(t, []string{"x1", "x2"}, m.Configuration(), "entering P enters every region")
}

func TestEnteringARegionEntersTheOthersByDefault(t *testing.T) {
	s := regions()
	s.Transitions = append(s.Transitions, ttrans{From: "Out", On: "deep", To: "y1"})
	m := start(t, s)
	fire(t, m, "leave")
	fire(t, m, "deep")
	assert.Equal(t, []string{"y1", "x2"}, m.Configuration())
}

func TestASharedTransitionIsCountedOnce(t *testing.T) {
	s := regions()
	s.Transitions = append(s.Transitions, ttrans{From: "P", On: "tick", Type: Internal, Do: []tact{incAct()}})
	m := start(t, s)
	fire(t, m, "tick")
	assert.Equal(t, 1, m.Context().N, "reached from both regions' leaves, it runs once")
}

func TestConflicts(t *testing.T) {
	s := regions()
	s.Transitions = append(s.Transitions,
		ttrans{From: "x1", On: "boom", To: "Out"},
		ttrans{From: "x2", On: "boom", To: "Out"},
		ttrans{From: "x1", On: "inner", To: "y1"},
		ttrans{From: "P", On: "inner", To: "Out"},
	)
	m := start(t, s)
	_, err := m.Fire(context.Background(), ev{kind: "boom"})
	require.ErrorIs(t, err, ErrConflict, "both exit P, from unrelated sources")

	fire(t, m, "inner")
	assert.Equal(t, []string{"y1", "x2"}, m.Configuration(),
		"x2 reaches P's transition, which exits x1 too; x1's own is inside P, so it wins and P's is dropped")
}

func TestTheDescendantWinsAConflict(t *testing.T) {
	s := regions()
	s.Transitions = append(s.Transitions,
		ttrans{From: "x1", On: "e", To: "Out", Do: []tact{logAct("from x1")}},
		ttrans{From: "P", On: "e", To: "Out", Do: []tact{logAct("from P")}}, // x2's candidate
	)
	m := start(t, s)
	fire(t, m, "e")
	assert.Equal(t, []string{"Out"}, m.Configuration())
	assert.Equal(t, []string{"from x1"}, m.Context().Log, "x1 is inside P, so its transition wins")
}

func TestEffectsComeBackInTheOrderTheyWereProduced(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "A"),
		{ID: "A", Parent: "Root", Exit: []tact{emitAct("exit A")}},
		{ID: "B", Parent: "Root", Entry: []tact{emitAct("entry B")}},
	}, Transitions: []ttrans{
		{From: "A", On: "go", To: "B", Emit: []string{"static"}, Do: []tact{emitAct("dynamic")}},
		{From: "B", On: "back", To: "A"},
	}}
	m := start(t, s)
	res := fire(t, m, "go")
	assert.Equal(t, []string{"exit A", "static", "dynamic", "entry B"}, res.Effects)
}

func TestChoicesTryBranchesInOrder(t *testing.T) {
	s := base()
	s.States = append(s.States, tstate{ID: "X", Parent: "Root", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{
		{When: when(1), To: "A2"},
		{When: tguard{Name: "positive", Fn: func(_ *tctx, e ev, _ View[string]) bool { return e.n > 0 }}, To: "B"},
		{To: "A1"},
	}})
	s.Transitions = append(s.Transitions, ttrans{From: "Root", On: "pick", To: "X"})
	for n, want := range map[int]string{1: "A2", 2: "B", 0: "A1"} {
		m := start(t, s)
		_, err := m.Fire(context.Background(), ev{kind: "pick", n: n})
		require.NoError(t, err)
		assert.Equal(t, []string{want}, m.Configuration(), "n=%d", n)
	}
}

func TestGuardsReadOtherRegionsAndTheContext(t *testing.T) {
	s := regions()
	s.Transitions = append(s.Transitions,
		ttrans{From: "y2", On: "c", When: inState("y1"), To: "x2"},
		ttrans{From: "y2", On: "c", Else: true, Type: Ignore},
		ttrans{From: "x1", On: "count", Type: Internal, When: ctxIs(0), Do: []tact{incAct()}},
		ttrans{From: "x1", On: "count", Else: true, Type: Ignore},
	)
	m := start(t, s)
	fire(t, m, "count")
	fire(t, m, "count")
	assert.Equal(t, 1, m.Context().N, "the guard reads the context, as it was before the step")

	fire(t, m, "a") // y1, y2
	fire(t, m, "c")
	assert.Equal(t, []string{"y1", "x2"}, m.Configuration(), "R2's guard sees R1 through its View")
}
