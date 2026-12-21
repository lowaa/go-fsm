package statechart_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
	"github.com/lowaa/go-statechart/charttest"
)

type genCtx struct {
	Timers statechart.Generations[string]
}

func (c *genCtx) Clone() *genCtx { return &genCtx{Timers: c.Timers.Clone()} }

func TestGenerationsZeroValueIsReady(t *testing.T) {
	var g statechart.Generations[string]
	assert.False(t, g.Current("a", 0))
	assert.False(t, g.Current("a", 1))
	_, ok := g.Gen("a")
	assert.False(t, ok)
	g.Disarm("a") // no panic on the zero value
	assert.Equal(t, 1, g.Arm("a"))
}

func TestGenerationsArmAndCurrent(t *testing.T) {
	var g statechart.Generations[string]
	a := g.Arm("a")
	b := g.Arm("b")
	assert.NotEqual(t, a, b, "numbers are shared across names")
	assert.True(t, g.Current("a", a))
	assert.True(t, g.Current("b", b))
	assert.False(t, g.Current("a", b), "another name's generation isn't current")
	got, ok := g.Gen("a")
	assert.True(t, ok)
	assert.Equal(t, a, got)
}

func TestGenerationsAreStaleAfterRearmAndDisarm(t *testing.T) {
	var g statechart.Generations[string]
	first := g.Arm("a")
	second := g.Arm("a")
	assert.Greater(t, second, first)
	assert.False(t, g.Current("a", first), "stale after re-arm")
	assert.True(t, g.Current("a", second))

	g.Disarm("a")
	assert.False(t, g.Current("a", second), "stale after disarm")
	_, ok := g.Gen("a")
	assert.False(t, ok)

	third := g.Arm("a")
	assert.Greater(t, third, second, "a number is never reused, even after a disarm")
	assert.False(t, g.Current("a", second))
}

func TestGenerationsCloneIsIndependent(t *testing.T) {
	var g statechart.Generations[string]
	a := g.Arm("a")
	c := g.Clone()
	assert.True(t, c.Current("a", a))

	c.Disarm("a")
	c.Arm("b")
	assert.True(t, g.Current("a", a), "the original is untouched")
	_, ok := g.Gen("b")
	assert.False(t, ok)

	assert.Equal(t, 2, g.Arm("z"), "the original's counter is its own")
	assert.Equal(t, 3, c.Arm("y"), "the clone carried the counter on")

	var zero statechart.Generations[string]
	z := zero.Clone()
	assert.Equal(t, 1, z.Arm("a"))
}

func TestGenerationsInAContextCloneDeeply(t *testing.T) {
	c := &genCtx{}
	c.Timers.Arm("a")
	c.Timers.Arm("b")
	charttest.AssertDeepClone(t, c)
}

// A context persisted and restored must keep generations stale across the
// restart: a timer armed before it must not match one armed after.
func TestGenerationsSurviveJSON(t *testing.T) {
	type persisted struct {
		Timers statechart.Generations[string]
	}
	var before persisted
	stale := before.Timers.Arm("dial")
	current := before.Timers.Arm("ping")
	before.Timers.Disarm("dial")

	data, err := json.Marshal(before)
	require.NoError(t, err)
	var after persisted
	require.NoError(t, json.Unmarshal(data, &after))

	assert.True(t, after.Timers.Equal(before.Timers))
	assert.True(t, after.Timers.Current("ping", current))
	assert.False(t, after.Timers.Current("dial", stale))
	assert.Greater(t, after.Timers.Arm("dial"), current, "the counter carries on, so no number is reused")
}

func TestGenerationsRejectImpossibleJSON(t *testing.T) {
	var g statechart.Generations[string]
	assert.ErrorContains(t, json.Unmarshal([]byte(`{"last":1,"current":[{"name":"a","gen":5}]}`), &g), "past the last issued")
	assert.Error(t, json.Unmarshal([]byte(`{"last":"x"}`), &g))
}

func TestGenerationsMarshalDeterministically(t *testing.T) {
	var g statechart.Generations[string]
	for _, n := range []string{"a", "b", "c", "d"} {
		g.Arm(n)
	}
	first, err := json.Marshal(g)
	require.NoError(t, err)
	for range 20 {
		again, err := json.Marshal(g)
		require.NoError(t, err)
		assert.Equal(t, string(first), string(again))
	}
}

func TestGenerationsEqual(t *testing.T) {
	var a, b statechart.Generations[string]
	assert.True(t, a.Equal(b))
	a.Arm("x")
	assert.False(t, a.Equal(b))
	b.Arm("x")
	assert.True(t, a.Equal(b))

	a.Disarm("x")
	assert.False(t, a.Equal(b), "the same counter, but nothing current")
	b.Arm("y")
	b.Disarm("x")
	b.Disarm("y")
	assert.False(t, a.Equal(b), "nothing current in either, but another counter")
}

func TestGenerationsArmed(t *testing.T) {
	var g statechart.Generations[string]
	assert.False(t, g.Armed("a"), "the zero value has nothing armed")
	g.Arm("a")
	assert.True(t, g.Armed("a"))
	assert.False(t, g.Armed("b"), "per name")
	g.Disarm("a")
	assert.False(t, g.Armed("a"))
	c := g.Clone()
	c.Arm("a")
	assert.False(t, g.Armed("a"), "a clone's arming isn't the original's")
}
