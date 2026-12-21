package statechart

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRestoreRoundTrips(t *testing.T) {
	s := held(DeepHistory, "")
	m := start(t, s)
	fire(t, m, "work")
	fire(t, m, "limit")
	snap := m.Snapshot()

	clearLog(m)
	r, err := define(t, s).Restore(&tctx{}, snap, nil)
	require.NoError(t, err)
	assert.Equal(t, m.Configuration(), r.Configuration())
	assert.Equal(t, snap, r.Snapshot())
	assert.Empty(t, r.Context().Log, "no entry action runs")
	fire(t, r, "reset")
	assert.Equal(t, []string{"Working"}, r.Configuration(), "the history came back too")
}

func TestRestoreRejects(t *testing.T) {
	def := define(t, regions())
	hist := define(t, held(DeepHistory, ""))
	shallow := define(t, held(ShallowHistory, ""))
	tests := map[string]struct {
		def  *tdef
		snap *Snapshot[string]
		want string
	}{
		"no leaves":                   {def, &Snapshot[string]{}, "no active leaves"},
		"an unknown leaf":             {def, &Snapshot[string]{Leaves: []string{"nope"}}, "isn't a state"},
		"a composite":                 {def, &Snapshot[string]{Leaves: []string{"R1"}}, "not a leaf"},
		"one region missing":          {def, &Snapshot[string]{Leaves: []string{"x1"}}, "1 of its 2 regions"},
		"two in one region":           {def, &Snapshot[string]{Leaves: []string{"x1", "y1", "x2"}}, "2 active children"},
		"a repeated leaf":             {def, &Snapshot[string]{Leaves: []string{"x1", "x1", "x2"}}, "listed twice"},
		"history, no history state":   {def, &Snapshot[string]{Leaves: []string{"Out"}, History: map[string][]string{"R1": {"x1"}}}, "has no history state"},
		"a record outside its parent": {hist, &Snapshot[string]{Leaves: []string{"Held"}, History: map[string][]string{"Running": {"Held"}}}, "isn't inside Running"},
		"a shallow record of two":     {shallow, &Snapshot[string]{Leaves: []string{"Held"}, History: map[string][]string{"Running": {"Idle", "Busy"}}}, "names 2 states"},
		"a shallow grandchild":        {shallow, &Snapshot[string]{Leaves: []string{"Held"}, History: map[string][]string{"Running": {"Working"}}}, "isn't a child state"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := tt.def.Restore(&tctx{}, tt.snap, nil)
			require.ErrorIs(t, err, ErrInvalidSnapshot)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

// An empty configuration is an empty list, never nil, so a persisted
// snapshot of an unstarted machine says [] rather than null.
func TestAnEmptyConfigurationIsntNil(t *testing.T) {
	m := define(t, counter()).New(&tctx{}, nil)
	assert.Equal(t, []string{}, m.Configuration())
	b, err := json.Marshal(m.Snapshot())
	require.NoError(t, err)
	assert.JSONEq(t, `{"Leaves": [], "History": {}}`, string(b))
}

func TestCanBeforeStartIsFalse(t *testing.T) {
	m := define(t, counter()).New(&tctx{}, nil)
	assert.False(t, m.Can(ev{kind: "go"}), "nothing is active to handle it")
}
