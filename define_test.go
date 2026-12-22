package statechart

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// base is a small valid machine the validation cases change one thing in:
// Root{A, B}, A{A1, A2}, with A1 -go-> A2 -back-> B.
func base() *tspec {
	return &tspec{
		Root: "Root",
		States: []tstate{
			comp("Root", "", "A"),
			comp("A", "Root", "A1"),
			leaf("A1", "A"),
			leaf("A2", "A"),
			leaf("B", "Root"),
		},
		Transitions: []ttrans{
			{From: "A1", On: "go", To: "A2"},
			{From: "A2", On: "back", To: "B"},
			{From: "B", On: "again", To: "A"},
		},
	}
}

func TestDefineAcceptsAValidSpec(t *testing.T) {
	_, err := Define(base())
	require.NoError(t, err)
}

type valueCtx struct{}

func (valueCtx) Clone() valueCtx { return valueCtx{} }

func TestDefineRejectsAValueContext(t *testing.T) {
	_, err := Define(&Spec[string, string, ev, valueCtx, string]{
		Root:   "R",
		States: []StateSpec[string, ev, valueCtx, string]{{ID: "R"}},
	})
	require.ErrorIs(t, err, ErrInvalidSpec)
	assert.ErrorContains(t, err, "isn't a pointer")
}

func TestDefineRejects(t *testing.T) {
	g := when(1)
	tests := map[string]struct {
		change func(s *tspec)
		want   string
	}{
		"a zero state ID":    {func(s *tspec) { s.States = append(s.States, leaf("", "Root")) }, "zero value as its ID"},
		"a duplicate state":  {func(s *tspec) { s.States = append(s.States, leaf("B", "Root")) }, "declared twice"},
		"an unknown parent":  {func(s *tspec) { s.States = append(s.States, leaf("C", "Nope")) }, "unknown parent"},
		"a second root":      {func(s *tspec) { s.States = append(s.States, leaf("C", "")) }, "has no parent, and isn't the root"},
		"a missing root":     {func(s *tspec) { s.Root = "Nope" }, "root Nope isn't declared"},
		"a cycle of parents": {func(s *tspec) { s.States = append(s.States, leaf("X", "Y"), comp("Y", "X", "X")) }, "cycle of parents"},
		"no initial":         {func(s *tspec) { s.States[1].Initial = "" }, "has no Initial"},
		"a foreign initial":  {func(s *tspec) { s.States[1].Initial = "B" }, "isn't its child"},
		// The root is state 0, so a "not found" check (-1) mustn't take it for one.
		"the root as an initial": {func(s *tspec) { s.States[1].Initial = "Root" }, "initial Root isn't its child"},
		"an initial on leaf":     {func(s *tspec) { s.States[4].Initial = "A" }, "only a composite takes"},
		"a leaf with child":      {func(s *tspec) { s.States = append(s.States, leaf("C", "B")) }, "has children"},
		"a choice with a child": {func(s *tspec) {
			s.States = append(s.States, tstate{ID: "X", Parent: "Root", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{{To: "B"}}}, leaf("C", "X"))
		}, "choice X has children"},
		"an unknown initial": {func(s *tspec) { s.States[1].Initial = "Nope" }, "initial Nope isn't a state"},
		"a history root":     {func(s *tspec) { s.States[0].Type, s.States[0].Initial = DeepHistory, "" }, "history Root has no parent"},
		"an unknown history default": {func(s *tspec) {
			s.States = append(s.States, tstate{ID: "H", Parent: "A", Type: DeepHistory, Default: "Nope"})
		}, "default Nope isn't a state"},
		"a choice's own transition": {func(s *tspec) {
			s.States = append(s.States, tstate{ID: "X", Parent: "Root", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{{To: "B"}}})
			s.Transitions = append(s.Transitions, ttrans{From: "X", On: "go", To: "B"})
		}, "choice X can't have transitions of its own"},
		"one region": {func(s *tspec) { s.States = append(s.States, par("P", "Root"), comp("R1", "P", "x"), leaf("x", "R1")) }, "needs at least two"},
		"a leaf region": {func(s *tspec) {
			s.States = append(s.States, par("P", "Root"), comp("R1", "P", "x"), leaf("x", "R1"), leaf("R2", "P"))
		}, "must be a composite"},
		"a guard with no name":   {func(s *tspec) { s.Transitions[0].When = tguard{Fn: g.Fn} }, "guard has no name"},
		"a guard with no fn":     {func(s *tspec) { s.Transitions[0].When = tguard{Name: "g"} }, "has no function"},
		"an action with no name": {func(s *tspec) { s.Transitions[0].Do = []tact{{Fn: logAct("x").Fn}} }, "action has no name"},
		"a zero event kind":      {func(s *tspec) { s.Transitions[0].On = "" }, "kind is the zero value"},
		"an unknown target":      {func(s *tspec) { s.Transitions[0].To = "Nope" }, "target Nope isn't a state"},
		"a normal self":          {func(s *tspec) { s.Transitions[0].To = "A1" }, "spelt Reenter"},
		"a normal without To":    {func(s *tspec) { s.Transitions[0].To = "" }, "needs a To"},
		"an internal with To":    {func(s *tspec) { s.Transitions[0].Type = Internal }, "has no To"},
		"a reenter to the root": {func(s *tspec) {
			s.Transitions = append(s.Transitions, ttrans{From: "A", On: "up", Type: Reenter, To: "Root"})
		}, "a reenter's target Root isn't inside its source"},
		"a reenter to the root through a choice": {func(s *tspec) {
			s.States = append(s.States, tstate{ID: "X", Parent: "A", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{{When: g, To: "A2"}, {To: "Root"}}})
			s.Transitions = append(s.Transitions, ttrans{From: "A", On: "up", Type: Reenter, To: "X"})
		}, "a reenter's target Root isn't inside its source"},
		"an ignore with actions": {func(s *tspec) {
			s.Transitions[0] = ttrans{From: "A1", On: "go", Type: Ignore, Do: []tact{logAct("x")}}
		}, "ignore has no actions"},
		"an else with a guard": {func(s *tspec) { s.Transitions[0].Else, s.Transitions[0].When = true, g }, "Else has no guard"},
		"two unguarded": {func(s *tspec) {
			s.Transitions = append(s.Transitions, ttrans{From: "A1", On: "go", To: "B"})
		}, "2 unguarded"},
		"unguarded beside guarded": {func(s *tspec) {
			s.Transitions = append(s.Transitions, ttrans{From: "A1", On: "go", When: g, To: "B"})
		}, "use Else"},
		"two elses": {func(s *tspec) {
			s.Transitions[0].When = g
			s.Transitions = append(s.Transitions, ttrans{From: "A1", On: "go", Else: true, To: "B"}, ttrans{From: "A1", On: "go", Else: true, To: "B"})
		}, "2 Else"},
		"an else alone":                 {func(s *tspec) { s.Transitions[0].Else = true }, "no guarded transition beside it"},
		"an unreachable state":          {func(s *tspec) { s.States = append(s.States, leaf("C", "Root")) }, "can't be reached"},
		"an unused but reachable state": {func(s *tspec) { s.States[4].Unused = true }, "marked Unused but is reachable"},
		"a default on a leaf":           {func(s *tspec) { s.States[4].Default = "A" }, "only a history state takes"},
		"branches on a leaf":            {func(s *tspec) { s.States[4].Branches = []BranchSpec[string, ev, *tctx, string]{{To: "A"}} }, "only a choice takes"},
		"an unknown state type":         {func(s *tspec) { s.States[4].Type = StateType(99) }, "unknown type 99"},
		"an unknown transition type":    {func(s *tspec) { s.Transitions[0].Type = TransitionType(99) }, "unknown transition type 99"},
		"an action with no fn":          {func(s *tspec) { s.States[4].Entry = []tact{{Name: "x"}} }, "action \"x\" has no function"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := base()
			tt.change(s)
			_, err := Define(s)
			require.ErrorIs(t, err, ErrInvalidSpec)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

func TestDefineReportsEveryProblem(t *testing.T) {
	s := base()
	s.Transitions[0].On = ""
	s.Transitions[1].To = "Nope"
	_, err := Define(s)
	require.Error(t, err)
	assert.ErrorContains(t, err, "zero value")
	assert.ErrorContains(t, err, "Nope isn't a state")
}

func TestDefineUnusedCoversDescendants(t *testing.T) {
	s := base()
	s.States = append(s.States, tstate{ID: "C", Parent: "Root", Type: Composite, Initial: "c1", Unused: true}, leaf("c1", "C"), leaf("c2", "C"))
	_, err := Define(s)
	require.NoError(t, err, "c1 and c2 are inside the unused C")
}

func TestTypeNames(t *testing.T) {
	assert.Equal(t, "shallow history", ShallowHistory.String())
	assert.Equal(t, "unknown", StateType(99).String())
	for typ, want := range map[TransitionType]string{Normal: "normal", Internal: "internal", Reenter: "reenter", Ignore: "ignore", 99: "unknown"} {
		assert.Equal(t, want, typ.String())
	}
}

func TestDefineUnusedExemptsWhatOnlyItReaches(t *testing.T) {
	s := base()
	s.States = append(s.States, tstate{ID: "C", Parent: "Root", Unused: true}, leaf("D", "Root"))
	s.Transitions = append(s.Transitions, ttrans{From: "C", On: "go", To: "D"})
	_, err := Define(s)
	require.NoError(t, err, "D is reachable only through the unused C")
}

// choices returns base with a choice X in Root and branches as given.
func choices(branches ...BranchSpec[string, ev, *tctx, string]) *tspec {
	s := base()
	s.States = append(s.States, tstate{ID: "X", Parent: "Root", Type: Choice, Branches: branches})
	s.Transitions = append(s.Transitions, ttrans{From: "B", On: "pick", To: "X"})
	return s
}

func TestDefineChoices(t *testing.T) {
	g := when(1)
	tests := map[string]struct {
		spec *tspec
		want string
	}{
		"no branches":            {choices(), "has no branches"},
		"a guarded last branch":  {choices(BranchSpec[string, ev, *tctx, string]{When: g, To: "A"}), "choice X branch 1, the last, has a guard"},
		"an unguarded early one": {choices(BranchSpec[string, ev, *tctx, string]{To: "A"}, BranchSpec[string, ev, *tctx, string]{To: "B"}), "choice X branch 1 has no guard, but only the last"},
		"a cycle": {func() *tspec {
			s := choices(BranchSpec[string, ev, *tctx, string]{When: g, To: "Y"}, BranchSpec[string, ev, *tctx, string]{To: "A"})
			s.States = append(s.States, tstate{ID: "Y", Parent: "Root", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{{When: g, To: "X"}, {To: "B"}}})
			return s
		}(), "cycle of choices"},
		"a cycle nothing targets": {func() *tspec {
			s := base()
			s.States = append(s.States,
				tstate{ID: "X", Parent: "Root", Type: Choice, Unused: true, Branches: []BranchSpec[string, ev, *tctx, string]{{When: g, To: "Y"}, {To: "A"}}},
				tstate{ID: "Y", Parent: "Root", Type: Choice, Unused: true, Branches: []BranchSpec[string, ev, *tctx, string]{{When: g, To: "X"}, {To: "B"}}})
			return s
		}(), "cycle of choices"},
		"entry actions on a choice": {func() *tspec {
			s := choices(BranchSpec[string, ev, *tctx, string]{To: "A"})
			s.States[len(s.States)-1].Entry = []tact{logAct("x")}
			return s
		}(), "never active"},
		"an initial choice": {func() *tspec {
			s := choices(BranchSpec[string, ev, *tctx, string]{To: "A"})
			s.States[0].Initial = "X"
			return s
		}(), "a choice; an entry with no transition"},
		"transitions on a choice": {func() *tspec {
			s := choices(BranchSpec[string, ev, *tctx, string]{To: "A"})
			s.Transitions = append(s.Transitions, ttrans{From: "X", On: "go", To: "B"})
			return s
		}(), "can't have transitions of its own"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Define(tt.spec)
			require.ErrorIs(t, err, ErrInvalidSpec)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

// regions is Root{P{R1{x1, y1}, R2{x2, y2}}, Out}.
func regions() *tspec {
	return &tspec{
		Root: "Root",
		States: []tstate{
			comp("Root", "", "P"),
			par("P", "Root"),
			comp("R1", "P", "x1"), leaf("x1", "R1"), leaf("y1", "R1"),
			comp("R2", "P", "x2"), leaf("x2", "R2"), leaf("y2", "R2"),
			leaf("Out", "Root"),
		},
		Transitions: []ttrans{
			{From: "x1", On: "a", To: "y1"},
			{From: "x2", On: "a", To: "y2"},
			{From: "P", On: "leave", To: "Out"},
			{From: "Out", On: "back", To: "P"},
		},
	}
}

func TestDefineRegionRules(t *testing.T) {
	tests := map[string]struct {
		add  ttrans
		want string
	}{
		"across regions":           {ttrans{From: "x1", On: "b", To: "y2"}, "different regions of P"},
		"into its own region":      {ttrans{From: "x1", On: "b", To: "R1"}, "into region R1 from inside it"},
		"to another region itself": {ttrans{From: "x1", On: "b", To: "R2"}, "different regions of P"},
		"a reenter on a region":    {ttrans{From: "R1", On: "b", Type: Reenter}, "reenter on a region"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := regions()
			s.Transitions = append(s.Transitions, tt.add)
			_, err := Define(s)
			require.ErrorIs(t, err, ErrInvalidSpec)
			assert.ErrorContains(t, err, tt.want)
		})
	}
	t.Run("a choice route across regions", func(t *testing.T) {
		s := regions()
		s.States = append(s.States, tstate{ID: "X", Parent: "R1", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{{When: when(1), To: "y1"}, {To: "y2"}}})
		s.Transitions = append(s.Transitions, ttrans{From: "x1", On: "b", To: "X"})
		_, err := Define(s)
		assert.ErrorContains(t, err, "different regions of P")
	})
	t.Run("targeting the parallel state is fine", func(t *testing.T) {
		s := regions()
		s.Transitions = append(s.Transitions, ttrans{From: "x1", On: "b", To: "P"}, ttrans{From: "P", On: "c", Type: Reenter})
		_, err := Define(s)
		require.NoError(t, err)
	})
}

// histories is Root{A{A1, A2, AH}, B}, with AH a history of type typ.
func histories(typ StateType, deflt string) *tspec {
	s := base()
	s.States = append(s.States, tstate{ID: "AH", Parent: "A", Type: typ, Default: deflt})
	s.Transitions[2].To = "AH"
	return s
}

func TestDefineHistoryRules(t *testing.T) {
	tests := map[string]struct {
		spec *tspec
		want string
	}{
		"in a parallel state": {func() *tspec {
			s := regions()
			s.States = append(s.States, tstate{ID: "H", Parent: "P", Type: DeepHistory})
			return s
		}(), "history belongs to a composite"},
		"two of a kind": {func() *tspec {
			s := histories(DeepHistory, "")
			s.States = append(s.States, tstate{ID: "AH2", Parent: "A", Type: DeepHistory})
			return s
		}(), "more than one deep history"},
		"a shallow default a grandchild": {func() *tspec {
			s := histories(ShallowHistory, "a3")
			s.States[2] = comp("A1", "A", "a3")
			s.States = append(s.States, leaf("a3", "A1"))
			return s
		}(), "isn't a direct child"},
		"a deep default outside": {histories(DeepHistory, "B"), "isn't inside A"},
		"the root as a default":  {histories(DeepHistory, "Root"), "Default Root isn't inside A"},
		"a pseudo default":       {histories(DeepHistory, "AH"), "is a deep history"},
		"from inside, not reenter": {func() *tspec {
			s := histories(DeepHistory, "")
			s.Transitions = append(s.Transitions, ttrans{From: "A1", On: "h", To: "AH"})
			return s
		}(), "from inside it"},
		"a reenter outside its source": {func() *tspec {
			s := histories(DeepHistory, "")
			s.Transitions = append(s.Transitions, ttrans{From: "A1", On: "h", Type: Reenter, To: "AH"})
			return s
		}(), "isn't inside its source"},
		"transitions of its own": {func() *tspec {
			s := histories(DeepHistory, "")
			s.Transitions = append(s.Transitions, ttrans{From: "AH", On: "h", To: "B"})
			return s
		}(), "can't have transitions of its own"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := Define(tt.spec)
			require.ErrorIs(t, err, ErrInvalidSpec)
			assert.ErrorContains(t, err, tt.want)
		})
	}
	t.Run("a reenter into its own history is fine", func(t *testing.T) {
		s := histories(DeepHistory, "")
		s.Transitions = append(s.Transitions, ttrans{From: "A", On: "h", Type: Reenter, To: "AH"})
		_, err := Define(s)
		require.NoError(t, err)
	})
}

func TestDefineReportsProblemsInDeclarationOrder(t *testing.T) {
	s := base()
	s.Transitions = append(s.Transitions,
		ttrans{From: "A1", On: "go", To: "B"},    // two unguarded on A1, go
		ttrans{From: "B", On: "again", To: "A2"}, // two unguarded on B, again
		ttrans{From: "A2", On: "back", To: "A"},  // two unguarded on A2, back
	)
	_, first := Define(s)
	require.Error(t, first)
	for range 20 {
		_, err := Define(s)
		require.Equal(t, first.Error(), err.Error())
	}
	msg := first.Error()
	assert.Less(t, strings.Index(msg, "A1 has"), strings.Index(msg, "A2 has"))
	assert.Less(t, strings.Index(msg, "A2 has"), strings.Index(msg, "B has"))
}

// A state's problems come in the order the states were declared too, not
// the tree's order: Late is declared before A, though A comes first in the
// tree.
func TestDefineReportsStateProblemsInDeclarationOrder(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "A"),
		{ID: "Late", Parent: "A", Initial: "A"},
		{ID: "A", Parent: "Root", Type: Composite},
	}}
	_, err := Define(s)
	require.Error(t, err)
	msg := err.Error()
	require.Contains(t, msg, "leaf Late")
	require.Contains(t, msg, "composite A has no Initial")
	assert.Less(t, strings.Index(msg, "leaf Late"), strings.Index(msg, "composite A has no Initial"))
}

// A definition is a copy: changing the spec it was made from, down to the
// slices of actions and effects, changes nothing it does.
func TestADefinitionDoesntChangeWithItsSpec(t *testing.T) {
	s := counter()
	s.States = append(s.States, tstate{ID: "X", Parent: "Root", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{
		{To: "A", Emit: []string{"branched"}},
	}})
	s.Transitions = append(s.Transitions, ttrans{From: "B", On: "x", To: "X"})
	s.States[2].Entry = []tact{incAct()} // B's
	def := define(t, s)
	m, err := def.Restore(&tctx{}, &Snapshot[string]{Leaves: []string{"A"}}, nil)
	require.NoError(t, err)

	s.Transitions[0].Type, s.Transitions[0].To = Ignore, ""
	s.Transitions[0].Emit[0] = "changed"
	s.Transitions[0].Do[0] = tact{Name: "changed"}
	s.States[1].ID = "Changed"
	s.States[2].Entry[0] = tact{Name: "changed"}
	s.States[3].Branches[0].Emit[0] = "changed"

	res, err := m.Fire(context.Background(), ev{kind: "go"})
	require.NoError(t, err)
	assert.Equal(t, []string{"went"}, res.Effects)
	assert.Equal(t, []string{"B"}, m.Configuration())
	assert.Equal(t, 2, m.Context().N, "the transition's and B's entry action, as they were defined")
	res, err = m.Fire(context.Background(), ev{kind: "x"})
	require.NoError(t, err)
	assert.Equal(t, []string{"branched"}, res.Effects)
	assert.Contains(t, def.Describe(), "on go -> B do inc")
}
