package fsm

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// held is Root{Running{Busy{Working, Refining}, Idle, RH}, Held}: Held
// interrupts Running, which remembers through RH where it was.
func held(typ StateType, deflt string) *tspec {
	return &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "Running"),
		comp("Running", "Root", "Idle"),
		comp("Busy", "Running", "Working"), leaf("Working", "Busy"), leaf("Refining", "Busy"),
		logged(leaf("Idle", "Running")),
		{ID: "RH", Parent: "Running", Type: typ, Default: deflt},
		leaf("Held", "Root"),
	}, Transitions: []ttrans{
		{From: "Idle", On: "work", To: "Busy"},
		{From: "Working", On: "refine", To: "Refining"},
		{From: "Running", On: "limit", To: "Held"},
		{From: "Held", On: "reset", To: "RH"},
		{From: "Running", On: "restart", Type: Reenter, To: "RH"},
	}}
}

func TestDeepHistoryRestoresTheWholeConfiguration(t *testing.T) {
	m := start(t, held(DeepHistory, ""))
	fire(t, m, "work")
	fire(t, m, "refine")
	fire(t, m, "limit")
	assert.Equal(t, []string{"Held"}, m.Configuration())
	assert.Equal(t, map[string][]string{"Running": {"Refining"}}, m.Snapshot().History)
	fire(t, m, "reset")
	assert.Equal(t, []string{"Refining"}, m.Configuration())
}

func TestShallowHistoryRestoresTheChildOnly(t *testing.T) {
	m := start(t, held(ShallowHistory, ""))
	fire(t, m, "work")
	fire(t, m, "refine")
	fire(t, m, "limit")
	assert.Equal(t, map[string][]string{"Running": {"Busy"}}, m.Snapshot().History)
	fire(t, m, "reset")
	assert.Equal(t, []string{"Working"}, m.Configuration(), "Busy is entered by default")
}

func TestHistoryWithoutARecordUsesItsDefault(t *testing.T) {
	heldNoRecord := &Snapshot[string]{Leaves: []string{"Held"}}

	m, err := define(t, held(DeepHistory, "Refining")).Restore(&tctx{}, heldNoRecord, nil)
	require.NoError(t, err)
	fire(t, m, "reset")
	assert.Equal(t, []string{"Refining"}, m.Configuration(), "with no record, the Default")

	m, err = define(t, held(DeepHistory, "")).Restore(&tctx{}, heldNoRecord, nil)
	require.NoError(t, err)
	fire(t, m, "reset")
	assert.Equal(t, []string{"Idle"}, m.Configuration(), "with no Default, the parent's initial entry")
}

func TestReenteringThroughHistoryLandsOnWhatItLeft(t *testing.T) {
	m := start(t, held(DeepHistory, ""))
	fire(t, m, "limit") // an earlier exit records Idle
	fire(t, m, "reset")
	fire(t, m, "work") // now in Working
	fire(t, m, "restart")
	assert.Equal(t, []string{"Working"}, m.Configuration(),
		"the exit records Working before history resolves, as in SCXML")
}

func TestReenteringThroughHistoryRunsEntryActions(t *testing.T) {
	m := start(t, held(DeepHistory, ""))
	fire(t, m, "limit")
	clearLog(m)
	fire(t, m, "reset")
	assert.Equal(t, []string{"entry:Idle"}, m.Context().Log)
}

// A deep record through a parallel state restores every region.
func TestDeepHistoryThroughAParallelState(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "C"),
		comp("C", "Root", "P"),
		par("P", "C"),
		comp("R1", "P", "x1"), leaf("x1", "R1"), leaf("y1", "R1"),
		comp("R2", "P", "x2"), leaf("x2", "R2"), leaf("y2", "R2"),
		{ID: "CH", Parent: "C", Type: DeepHistory},
		leaf("Away", "Root"),
	}, Transitions: []ttrans{
		{From: "x1", On: "a", To: "y1"},
		{From: "x2", On: "b", To: "y2"},
		{From: "C", On: "away", To: "Away"},
		{From: "Away", On: "back", To: "CH"},
	}}
	for i := range s.States { // whatever is declared first
		m := start(t, rotated(s, i))
		fire(t, m, "b")
		fire(t, m, "away")
		fire(t, m, "back")
		// Sibling order is declaration order, so only the set is fixed.
		assert.ElementsMatch(t, []string{"x1", "y2"}, m.Configuration(), "%s first", s.States[i].ID)
	}
}

func TestAShallowHistoryOverADeepRecord(t *testing.T) {
	s := held(DeepHistory, "")
	s.States = append(s.States, tstate{ID: "RS", Parent: "Running", Type: ShallowHistory})
	s.Transitions = append(s.Transitions, ttrans{From: "Held", On: "shallow", To: "RS"})
	for i := range s.States { // whatever is declared first
		m := start(t, rotated(s, i))
		fire(t, m, "work")
		fire(t, m, "refine")
		fire(t, m, "limit")
		assert.Equal(t, map[string][]string{"Running": {"Refining"}}, m.Snapshot().History, "the deep form is kept")
		fire(t, m, "shallow")
		assert.Equal(t, []string{"Working"}, m.Configuration(), "%s first: the shallow one takes the child holding it, Busy, by default", s.States[i].ID)
	}
}

// rotated declares spec's states starting at the i'th, so each state in turn
// is at index 0: the engine must never treat a state's index as special.
func rotated(spec *tspec, i int) *tspec {
	s := *spec
	s.States = append(slices.Clone(spec.States[i:]), spec.States[:i]...)
	return &s
}

// History doesn't depend on the order states are declared in, the history
// state or its default declared first included.
func TestHistoryWhateverTheDeclarationOrder(t *testing.T) {
	scenarios := []struct {
		name   string
		spec   func() *tspec
		from   *Snapshot[string]
		events []string
		want   []string
		record map[string][]string
	}{
		{"deep", func() *tspec { return held(DeepHistory, "") }, nil,
			[]string{"work", "refine", "limit", "reset"}, []string{"Refining"}, map[string][]string{"Running": {"Refining"}}},
		{"shallow", func() *tspec { return held(ShallowHistory, "") }, nil,
			[]string{"work", "refine", "limit", "reset"}, []string{"Working"}, map[string][]string{"Running": {"Busy"}}},
		{"deep default", func() *tspec { return held(DeepHistory, "Refining") }, &Snapshot[string]{Leaves: []string{"Held"}},
			[]string{"reset"}, []string{"Refining"}, map[string][]string{}},
		{"shallow default", func() *tspec { return held(ShallowHistory, "Busy") }, &Snapshot[string]{Leaves: []string{"Held"}},
			[]string{"reset"}, []string{"Working"}, map[string][]string{}},
	}
	for _, sc := range scenarios {
		for i := range sc.spec().States {
			spec := rotated(sc.spec(), i)
			t.Run(fmt.Sprintf("%s/%s first", sc.name, spec.States[0].ID), func(t *testing.T) {
				var m *tmach
				if sc.from == nil {
					m = start(t, spec)
				} else {
					var err error
					m, err = define(t, spec).Restore(&tctx{}, sc.from, nil)
					require.NoError(t, err)
				}
				for _, k := range sc.events {
					fire(t, m, k)
				}
				assert.Equal(t, sc.want, m.Configuration())
				assert.Equal(t, sc.record, m.Snapshot().History)
			})
		}
	}
}

// An observer with no commit hook still gets the snapshots before and after.
func TestObserverWithoutACommitHookSeesSnapshots(t *testing.T) {
	obs := &snapObserver{}
	m := define(t, counter()).New(&tctx{}, &Options[string, ev]{Observer: obs})
	_, err := m.Start(context.Background(), ev{kind: "start"})
	require.NoError(t, err)
	fire(t, m, "go")
	require.Len(t, obs.to, 2)
	assert.Equal(t, []string{"A"}, obs.to[0].Leaves)
	assert.Equal(t, []string{"A"}, obs.from[1].Leaves)
	assert.Equal(t, []string{"B"}, obs.to[1].Leaves)
}

type snapObserver struct{ from, to []*Snapshot[string] }

func (o *snapObserver) Microstep(_ ev, _ []string, from, to *Snapshot[string]) {
	o.from, o.to = append(o.from, from), append(o.to, to)
}
func (o *snapObserver) Dropped(ev, bool, *Snapshot[string]) {}
