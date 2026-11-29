package fsm

import (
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
	m := start(t, s)
	fire(t, m, "b")
	fire(t, m, "away")
	fire(t, m, "back")
	assert.Equal(t, []string{"x1", "y2"}, m.Configuration())
}

func TestAShallowHistoryOverADeepRecord(t *testing.T) {
	s := held(DeepHistory, "")
	s.States = append(s.States, tstate{ID: "RS", Parent: "Running", Type: ShallowHistory})
	s.Transitions = append(s.Transitions, ttrans{From: "Held", On: "shallow", To: "RS"})
	m := start(t, s)
	fire(t, m, "work")
	fire(t, m, "refine")
	fire(t, m, "limit")
	assert.Equal(t, map[string][]string{"Running": {"Refining"}}, m.Snapshot().History, "the deep form is kept")
	fire(t, m, "shallow")
	assert.Equal(t, []string{"Working"}, m.Configuration(), "the shallow one takes the child holding it, Busy, by default")
}
