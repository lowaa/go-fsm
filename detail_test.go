package statechart

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// settle is Root{Idle, Done, Failed, Route, Route2}: Idle -finish-> Route, a
// choice whose branches have actions and effects, one of them leading on to a
// second choice. The transition and every action log, so the order shows.
func settle() *tspec {
	return &tspec{
		Root: "Root",
		States: []tstate{
			comp("Root", "", "Idle"),
			logged(leaf("Idle", "Root")),
			logged(leaf("Done", "Root")),
			logged(leaf("Failed", "Root")),
			{ID: "Route", Parent: "Root", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{
				{Name: "clean", When: when(0), To: "Done", Do: []tact{logAct("branch:clean")}, Emit: []string{"clean"}},
				{To: "Route2", Do: []tact{logAct("branch:other")}, Emit: []string{"other"}},
			}},
			{ID: "Route2", Parent: "Root", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{
				{Name: "retry", When: when(1), To: "Idle", Do: []tact{logAct("branch:retry")}},
				{Name: "fail", To: "Failed", Do: []tact{logAct("branch:fail"), emitAct("failed")}},
			}},
		},
		Transitions: []ttrans{
			{Name: "finish", From: "Idle", On: "finish", To: "Route", Do: []tact{logAct("finish")}, Emit: []string{"finishing"}},
			{From: "Done", On: "back", To: "Idle"},
			{From: "Failed", On: "back", To: "Idle"},
		},
	}
}

func TestBranchActionsRunAfterTheTransitionsAndBeforeEntries(t *testing.T) {
	m := start(t, settle())
	clearLog(m)
	res, err := m.Fire(context.Background(), ev{kind: "finish", n: 2})
	require.NoError(t, err)
	assert.Equal(t, []string{"Failed"}, m.Configuration())
	assert.Equal(t, []string{"exit:Idle", "finish", "branch:other", "branch:fail", "entry:Failed"}, m.Context().Log)
	assert.Equal(t, []string{"finishing", "other", "failed"}, res.Effects,
		"each branch's static effects, then its actions', after the transition's")
}

func TestOnlyTheBranchesTakenRun(t *testing.T) {
	m := start(t, settle())
	clearLog(m)
	res, err := m.Fire(context.Background(), ev{kind: "finish", n: 0})
	require.NoError(t, err)
	assert.Equal(t, []string{"exit:Idle", "finish", "branch:clean", "entry:Done"}, m.Context().Log)
	assert.Equal(t, []string{"finishing", "clean"}, res.Effects)
}

func TestARefusedCommitDropsBranchEffects(t *testing.T) {
	m := start(t, settle())
	m.OnCommit((&recordingHook{fail: assert.AnError}).commit)
	res, err := m.Fire(context.Background(), ev{kind: "finish", n: 0})
	require.ErrorIs(t, err, ErrCommit)
	assert.Empty(t, res.Effects)
	assert.Equal(t, []string{"Idle"}, m.Configuration())
}

func TestTakenNamesTheBranches(t *testing.T) {
	tests := map[string]struct {
		n     int
		to    string
		taken []string
	}{
		"one choice":  {0, "Done", []string{"clean"}},
		"two choices": {1, "Idle", []string{"Route --2--> Route2", "retry"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			m := start(t, settle())
			h := &recordingHook{}
			m.OnCommit(h.commit)
			_, err := m.Fire(context.Background(), ev{kind: "finish", n: tc.n})
			require.NoError(t, err)
			require.Len(t, h.commits, 1)
			assert.Equal(t, []string{"finish"}, takenNames(h.commits[0].Taken))
			assert.Equal(t, []Taken[string]{{Name: "finish", From: "Idle", To: tc.to, Branches: tc.taken}}, h.commits[0].Taken)
		})
	}
}

// A parallel move names each region, so two regions' transitions of one name
// can be told apart.
func TestTakenSaysWhichRegion(t *testing.T) {
	s := regions()
	s.Transitions[0].Name, s.Transitions[1].Name = "started", "started"
	s.Transitions = append(s.Transitions, ttrans{From: "y1", On: "poke", Type: Internal})
	m := start(t, s)
	h := &recordingHook{}
	m.OnCommit(h.commit)
	fire(t, m, "a")
	fire(t, m, "poke")
	fire(t, m, "leave")
	require.Len(t, h.commits, 3)
	assert.Equal(t, []Taken[string]{
		{Name: "started", Region: "R1", From: "x1", To: "y1"},
		{Name: "started", Region: "R2", From: "x2", To: "y2"},
	}, h.commits[0].Taken)
	assert.Equal(t, []Taken[string]{{Name: "y1 --poke--> internal", Region: "R1", From: "y1"}}, h.commits[1].Taken,
		"an internal transition has no To")
	assert.Equal(t, []Taken[string]{{Name: "P --leave--> Out", From: "P", To: "Out"}}, h.commits[2].Taken,
		"a parallel state isn't inside a region of its own")
}

func TestStartTakesNothing(t *testing.T) {
	m := define(t, counter()).New(&tctx{}, nil)
	h := &recordingHook{}
	m.OnCommit(h.commit)
	_, err := m.Start(context.Background(), ev{kind: "start"})
	require.NoError(t, err)
	require.Len(t, h.commits, 1)
	assert.Empty(t, h.commits[0].Taken)
	assert.Empty(t, h.commits[0].Notes)
}

func noteAct(s string) tact {
	return tact{Name: "note " + s, Fn: func(_ context.Context, _ *tctx, _ ev, o tout) { o.Note(s) }}
}

func TestNotesReachTheCommitInTheOrderTheActionsRan(t *testing.T) {
	s := counter()
	s.States[1].Exit = []tact{noteAct("left A")}
	s.States[2].Entry = []tact{noteAct("arrived")}
	s.Transitions[0].Do = []tact{noteAct("exit 3")}
	m := start(t, s)
	h := &recordingHook{}
	m.OnCommit(h.commit)
	fire(t, m, "go")
	require.Len(t, h.commits, 1)
	assert.Equal(t, []Note[string]{
		{Text: "left A", Taken: -1}, {Text: "exit 3", Transition: "A --go--> B"}, {Text: "arrived", Taken: -1},
	}, h.commits[0].Notes)
	fire(t, m, "back")
	assert.Empty(t, h.commits[1].Notes, "notes belong to their own microstep")
}

// Each note names its region and, for a transition's action, its transition,
// so a hook can take one region's notes and leave the others'.
func TestNotesSayWhereTheyCameFrom(t *testing.T) {
	s := regions()
	byID := func(id string) *tstate {
		i := slices.IndexFunc(s.States, func(st tstate) bool { return st.ID == id })
		return &s.States[i]
	}
	byID("x1").Exit = []tact{noteAct("left x1")}
	byID("R2").Exit = []tact{noteAct("left R2")}
	byID("Out").Entry = []tact{noteAct("out")}
	s.Transitions[1].Do = []tact{noteAct("x2 to y2")} // the second of the step's two
	s.Transitions[2].Do = []tact{noteAct("leaving")}
	m := start(t, s)
	h := &recordingHook{}
	m.OnCommit(h.commit)
	fire(t, m, "a")
	fire(t, m, "leave")
	require.Len(t, h.commits, 2)
	assert.Equal(t, []Note[string]{
		{Text: "left x1", Region: "R1", Taken: -1},
		{Text: "x2 to y2", Region: "R2", Transition: "x2 --a--> y2", Taken: 1},
	}, h.commits[0].Notes)
	assert.Equal(t, []Note[string]{
		{Text: "left R2", Region: "R2", Taken: -1}, // a region is its own region
		{Text: "leaving", Transition: "P --leave--> Out"},
		{Text: "out", Taken: -1},
	}, h.commits[1].Notes)
}

// exitedAct logs, for each state asked about, whether the microstep exits
// it.
func exitedAct(states ...string) tact {
	return tact{Name: "exited?", Fn: func(_ context.Context, c *tctx, _ ev, o tout) {
		for _, s := range states {
			if o.Exited(s) {
				c.Log = append(c.Log, "exited "+s)
			}
		}
	}}
}

func TestExitedSaysWhatTheMicrostepExits(t *testing.T) {
	s := base()
	s.States = append(s.States, leaf("C", "A"))
	s.Transitions = append(s.Transitions,
		ttrans{From: "A2", On: "redo", Type: Reenter},
		ttrans{From: "A", On: "restart", Type: Reenter, To: "C"},
	)
	probe := exitedAct("Root", "A", "A1", "A2", "B", "C", "nope")
	s.States[2].Entry = []tact{probe} // A1
	s.States[3].Entry = []tact{probe} // A2
	s.States[5].Entry = []tact{probe} // C
	s.States[4].Exit = []tact{probe}  // B

	m := start(t, s)
	assert.Empty(t, m.Context().Log, "Start exits nothing")

	tests := []struct {
		kind string
		want []string
	}{
		{"go", []string{"exited A1"}},   // a move between siblings
		{"redo", []string{"exited A2"}}, // a reenter exits its source
		{"back", nil},                   // B's entry has no probe
		// B's exit action and A1's entry action get the same answer.
		{"again", []string{"exited B", "exited B"}},
		{"restart", []string{"exited A", "exited A1"}}, // A, and what was active inside it
	}
	for _, tc := range tests {
		clearLog(m)
		fire(t, m, tc.kind)
		assert.Equal(t, tc.want, m.Context().Log, tc.kind)
	}
}

func TestDefineChecksBranches(t *testing.T) {
	tests := map[string]struct {
		branch BranchSpec[string, ev, *tctx, string]
		want   string
	}{
		"an unnamed action":          {BranchSpec[string, ev, *tctx, string]{To: "A", Do: []tact{{Fn: incAct().Fn}}}, "branch 1: an action has no name"},
		"an action with no function": {BranchSpec[string, ev, *tctx, string]{To: "A", Do: []tact{{Name: "x"}}}, `action "x" has no function`},
		"a line break":               {BranchSpec[string, ev, *tctx, string]{Name: "a\nb", To: "A"}, "branch 1: its Name has a line break"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Define(choices(tc.branch))
			require.ErrorIs(t, err, ErrInvalidSpec)
			assert.ErrorContains(t, err, tc.want)
		})
	}
}

// Define names a route error's row, as transitions may share a name.
func TestRouteErrorsNameTheRow(t *testing.T) {
	s := regions()
	s.Transitions = append(s.Transitions,
		ttrans{Name: "crashed", From: "x1", On: "z", To: "x2"},
		ttrans{Name: "crashed", From: "x2", On: "z", To: "x1"},
	)
	_, err := Define(s)
	require.ErrorIs(t, err, ErrInvalidSpec)
	assert.ErrorContains(t, err, "transition 4 (crashed): x1 and x2 are in different regions of P")
	assert.ErrorContains(t, err, "transition 5 (crashed): x2 and x1 are in different regions of P")
}

// ErrAmbiguous names the transitions whose guards passed.
func TestAmbiguityNamesTheTransitions(t *testing.T) {
	s := counter()
	s.Transitions[0].When = when(0)
	s.Transitions = append(s.Transitions, ttrans{Name: "also go", From: "A", On: "go", When: when(0), To: "B"})
	m := start(t, s)
	_, err := m.Fire(context.Background(), ev{kind: "go"})
	require.ErrorIs(t, err, ErrAmbiguous)
	assert.ErrorContains(t, err, `2 guards on A for go: transition 0 (A --go--> B), transition 4 (also go)`)
}
