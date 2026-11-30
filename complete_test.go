package fsm

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nested is Root{P{R1{a1, Q{Q1{q1a, q1b}, Q2{q2a, q2b}}}, R2{M{m1, m2}, b1}}, Out}:
// a parallel state inside a region, and a composite inside a composite.
func nested() *tspec {
	return &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "P"),
		par("P", "Root"),
		comp("R1", "P", "a1"), leaf("a1", "R1"), par("Q", "R1"),
		comp("Q1", "Q", "q1a"), leaf("q1a", "Q1"), leaf("q1b", "Q1"),
		comp("Q2", "Q", "q2a"), leaf("q2a", "Q2"), leaf("q2b", "Q2"),
		comp("R2", "P", "M"), comp("M", "R2", "m1"), leaf("m1", "M"), leaf("m2", "M"), leaf("b1", "R2"),
		leaf("Out", "Root"),
	}, Transitions: []ttrans{
		{From: "a1", On: "q", To: "Q"},
		{From: "m1", On: "m", To: "m2"},
		{From: "m2", On: "b", To: "b1"},
		{From: "q1a", On: "n", To: "q1b"},
		{From: "q2a", On: "n", To: "q2b"},
		{From: "P", On: "leave", To: "Out"},
	}}
}

func TestComplete(t *testing.T) {
	def := define(t, nested())
	tests := map[string]struct {
		leaves []string
		want   []string
	}{
		"empty is the initial configuration": {nil, []string{"a1", "m1"}},
		"one region's leaf":                  {[]string{"b1"}, []string{"a1", "b1"}},
		"a leaf in a nested parallel":        {[]string{"q1b"}, []string{"q1b", "q2a", "m1"}},
		"a leaf deep in a composite":         {[]string{"m2"}, []string{"a1", "m2"}},
		"a leaf outside the parallel":        {[]string{"Out"}, []string{"Out"}},
		"already complete":                   {[]string{"q1a", "q2b", "m2"}, []string{"q1a", "q2b", "m2"}},
		"two nested regions given":           {[]string{"q2b", "b1"}, []string{"q1a", "q2b", "b1"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := def.Complete(&Snapshot[string]{Leaves: tt.leaves})
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Leaves)
			m, err := def.Restore(&tctx{}, got, nil)
			require.NoError(t, err, "the result passes Restore")
			assert.Equal(t, tt.want, m.Configuration())
		})
	}
}

func TestCompleteOfNothingIsWhatStartReaches(t *testing.T) {
	for name, spec := range map[string]func() *tspec{"nested": nested, "regions": regions, "base": base} {
		t.Run(name, func(t *testing.T) {
			m := start(t, spec())
			got, err := define(t, spec()).Complete(&Snapshot[string]{})
			require.NoError(t, err)
			assert.Equal(t, m.Snapshot().Leaves, got.Leaves)
		})
	}
}

func TestCompleteKeepsHistoryAndDoesNotAliasIt(t *testing.T) {
	def := define(t, held(DeepHistory, ""))
	in := &Snapshot[string]{Leaves: []string{"Held"}, History: map[string][]string{"Running": {"Refining"}}}
	got, err := def.Complete(in)
	require.NoError(t, err)
	assert.Equal(t, []string{"Held"}, got.Leaves)
	assert.Equal(t, in.History, got.History)

	got.History["Running"][0] = "changed"
	assert.Equal(t, []string{"Refining"}, in.History["Running"], "the result owns its records")

	m, err := def.Restore(&tctx{}, in, nil)
	require.NoError(t, err)
	fire(t, m, "reset")
	assert.Equal(t, []string{"Refining"}, m.Configuration())
}

func TestCompleteRunsNoAction(t *testing.T) {
	s := held(DeepHistory, "")
	got, err := define(t, s).Complete(&Snapshot[string]{})
	require.NoError(t, err)
	assert.Equal(t, []string{"Idle"}, got.Leaves, "Idle logs on entry, but nothing ran: there's no context to log to")
}

func TestCompleteRejects(t *testing.T) {
	def := define(t, nested())
	tests := map[string]struct {
		snap *Snapshot[string]
		want string
	}{
		"nil":               {nil, "no snapshot"},
		"unknown":           {&Snapshot[string]{Leaves: []string{"nope"}}, "isn't a state"},
		"a composite":       {&Snapshot[string]{Leaves: []string{"R1"}}, "not a leaf"},
		"a parallel":        {&Snapshot[string]{Leaves: []string{"P"}}, "not a leaf"},
		"two in one":        {&Snapshot[string]{Leaves: []string{"q1a", "q1b"}}, "two active children"},
		"two across levels": {&Snapshot[string]{Leaves: []string{"a1", "q1a"}}, "two active children"},
		"two at the root":   {&Snapshot[string]{Leaves: []string{"Out", "m1"}}, "two active children"},
		"a repeated leaf":   {&Snapshot[string]{Leaves: []string{"m1", "m1"}}, "listed twice"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := def.Complete(tt.snap)
			require.ErrorIs(t, err, ErrInvalidSnapshot)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

func TestLeafIn(t *testing.T) {
	def := define(t, nested())
	snap := &Snapshot[string]{Leaves: []string{"q1b", "q2a", "m2"}}
	tests := map[string]struct {
		snap   *Snapshot[string]
		region string
		want   string
		ok     bool
	}{
		"a region with one leaf":     {snap, "R2", "m2", true},
		"a nested composite":         {snap, "Q1", "q1b", true},
		"the leaf itself":            {snap, "m2", "m2", true},
		"a region with two leaves":   {snap, "R1", "", false},
		"the parallel state":         {snap, "P", "", false},
		"nothing active inside":      {snap, "Out", "", false},
		"an unknown region":          {snap, "nope", "", false},
		"a nil snapshot":             {nil, "R1", "", false},
		"an inactive sibling region": {&Snapshot[string]{Leaves: []string{"m2"}}, "R1", "", false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got, ok := def.LeafIn(tt.snap, tt.region)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCompleteChecksTheHistoryItKeeps(t *testing.T) {
	def := define(t, held(DeepHistory, ""))
	for name, hist := range map[string]map[string][]string{
		"an unknown parent":      {"Nope": {"Idle"}},
		"no history state":       {"Busy": {"Working"}},
		"a record outside":       {"Running": {"Held"}},
		"two leaves in a record": {"Running": {"Working", "Refining"}},
		"an empty deep record":   {"Running": {}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := def.Complete(&Snapshot[string]{Leaves: []string{"Held"}, History: hist})
			require.ErrorIs(t, err, ErrInvalidSnapshot)
		})
	}
}

// With the root declared last, its index isn't 0: a check that stops walking
// up at index 0 rather than at the top would miss a conflict at the root.
func TestCompleteWithTheRootDeclaredLast(t *testing.T) {
	s := nested()
	s.States = append(s.States[1:], s.States[0])
	def := define(t, s)
	_, err := def.Complete(&Snapshot[string]{Leaves: []string{"Out", "m1"}})
	require.ErrorIs(t, err, ErrInvalidSnapshot, "Out and m1 are two active children of the root")
	got, err := def.Complete(&Snapshot[string]{Leaves: []string{"m1"}})
	require.NoError(t, err)
	_, err = def.Restore(&tctx{}, got, nil)
	require.NoError(t, err)
}

func TestInside(t *testing.T) {
	def := define(t, nested())
	tests := map[string]struct {
		s, anc string
		want   bool
	}{
		"a child":           {"P", "Root", true},
		"a deep descendant": {"q1b", "P", true},
		"itself":            {"P", "P", false},
		"an ancestor":       {"Root", "q1a", false},
		"a sibling region":  {"m1", "R1", false},
		"an unknown state":  {"nope", "Root", false},
		"an unknown anc":    {"a1", "nope", false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, def.Inside(tt.s, tt.anc))
		})
	}
}

func TestFallbacks(t *testing.T) {
	tests := map[string]struct {
		trans []ttrans
		want  []string
	}{
		"none in the spec": {nil, nil},
		"root above a region's leaf": {[]ttrans{
			{From: "Root", On: "k", Type: Internal}, {From: "m1", On: "k", To: "m2"},
		}, []string{"k"}},
		"the parallel state itself": {[]ttrans{
			{From: "P", On: "k", Type: Internal}, {From: "a1", On: "k", Type: Internal},
		}, []string{"k"}},
		"a region above a nested parallel": {[]ttrans{
			{From: "R1", On: "k", Type: Internal}, {From: "q1a", On: "k", To: "q1b"},
		}, []string{"k"}},
		"no parallel between": {[]ttrans{
			{From: "M", On: "k", Type: Internal}, {From: "m1", On: "k", To: "m2"},
		}, nil},
		"an ignore outside": {[]ttrans{
			{From: "Root", On: "k", Type: Ignore}, {From: "m1", On: "k", To: "m2"},
		}, nil},
		"an ignore inside": {[]ttrans{
			{From: "Root", On: "k", Type: Internal}, {From: "m1", On: "k", Type: Ignore},
		}, nil},
		"two regions, neither inside the other": {[]ttrans{
			{From: "a1", On: "k", Type: Internal}, {From: "m1", On: "k", To: "m2"},
		}, nil},
		"in the order first declared": {[]ttrans{
			{From: "m1", On: "z", To: "m2"}, {From: "m1", On: "y", To: "m2"},
			{From: "Root", On: "y", Type: Internal}, {From: "Root", On: "z", Type: Internal},
		}, []string{"z", "y"}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			// nested's own transitions, which reach every state, pair none.
			spec := nested()
			spec.Transitions = append(spec.Transitions, tt.trans...)
			assert.Equal(t, tt.want, define(t, spec).Fallbacks())
		})
	}
}
