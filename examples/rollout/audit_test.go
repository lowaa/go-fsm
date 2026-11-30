package rollout

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roundTrip is a row as a store that keeps JSON gives it back.
func roundTrip(t *testing.T, row *Row) *Row {
	t.Helper()
	b, err := json.Marshal(row)
	require.NoError(t, err)
	var back Row
	require.NoError(t, json.Unmarshal(b, &back))
	return &back
}

// A paused row from before the Approval region existed has a deep history
// record without it too, which Complete fills in as it does the leaves.
func TestCompleteFillsInTheHistoryOfAnOlderRow(t *testing.T) {
	old := &Row{Version: 1, Context: populated(), Snapshot: &Snapshot{
		Leaves:  []State{Paused},
		History: map[State][]State{Rollout: {Baking, Degraded}},
	}}
	got, err := NewDefinition().Complete(old.Snapshot)
	require.NoError(t, err)
	assert.Equal(t, []State{Baking, Degraded, Pending}, got.History[Rollout])

	m, err := restore(NewDefinition(), roundTrip(t, old), nil)
	require.NoError(t, err)
	assert.Equal(t, []State{Paused}, m.Configuration())
	assert.Equal(t, map[State][]State{Rollout: {Baking, Degraded, Pending}}, m.Snapshot().History)
}

func TestCompleteRejectsWhatItCantComplete(t *testing.T) {
	for _, snap := range []*Snapshot{
		{Leaves: []State{Baking, Shifting}},
		{Leaves: []State{Paused}, History: map[State][]State{Rollout: {Idle}}},
		{Leaves: []State{Paused}, History: map[State][]State{Rollout: {Baking, Shifting}}},
	} {
		_, err := restore(NewDefinition(), &Row{Version: 1, Context: populated(), Snapshot: snap}, nil)
		assert.ErrorIs(t, err, ErrRow, "%v", snap)
	}
}

func TestTakenNamesWhereItLanded(t *testing.T) {
	assert.Equal(t, "Idle --Start--> Rollout", takenString(&takenT{Name: "Idle --Start--> Rollout", To: Rollout}))
	assert.Equal(t, "recover -> RolloutH", takenString(&takenT{Name: "recover", To: RolloutH}))
	assert.Equal(t, "Baking --Timeout--> Advance [last step] -> Done",
		takenString(&takenT{Name: "Baking --Timeout--> Advance", To: Done, Branches: []string{"last step"}}))
	assert.Equal(t, "sample", takenString(&takenT{Name: "sample"}), "an internal transition lands nowhere")
}
