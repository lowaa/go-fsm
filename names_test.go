package statechart

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func named() *tspec {
	s := counter()
	s.Transitions[0].Name = "dispatch"
	return s
}

func TestATransitionNameAppearsInErrors(t *testing.T) {
	s := named()
	s.Transitions = append(s.Transitions, ttrans{Name: "broken", From: "B", On: "oops"})
	_, err := Define(s)
	require.ErrorIs(t, err, ErrInvalidSpec)
	assert.ErrorContains(t, err, "transition 4 (broken): a normal transition needs a To")

	s = regions()
	s.Transitions = append(s.Transitions,
		ttrans{Name: "left", From: "x1", On: "boom", To: "Out"},
		ttrans{Name: "right", From: "x2", On: "boom", To: "Out"},
	)
	_, err = start(t, s).Fire(context.Background(), ev{kind: "boom"})
	require.ErrorIs(t, err, ErrConflict)
	assert.ErrorContains(t, err, "left and right exit the same states")
}

func TestATransitionNameIsWhatTheObserverAndCommitSee(t *testing.T) {
	obs := &recordingObserver{dropped: map[string]bool{}}
	m := define(t, named()).New(&tctx{}, &Options[string, ev]{Observer: obs})
	h := &recordingHook{}
	m.OnCommit(h.commit)
	_, err := m.Start(context.Background(), ev{kind: "start"})
	require.NoError(t, err)
	fire(t, m, "go")
	fire(t, m, "back")

	assert.Equal(t, [][]string{{}, {"dispatch"}, {"B --back--> A"}}, obs.steps)
	require.Len(t, h.commits, 3)
	assert.Empty(t, h.commits[0].Taken, "Start's initial microstep has none")
	assert.True(t, h.commits[0].Start, "and says it's Start's")
	assert.False(t, h.commits[1].Start)
	assert.Equal(t, []string{"dispatch"}, takenNames(h.commits[1].Taken))
	assert.Equal(t, []string{"B --back--> A"}, takenNames(h.commits[2].Taken), "an unnamed one keeps its default")
}

func TestCommitTransitionsAreInTheOrderTheyRan(t *testing.T) {
	m := start(t, regions())
	h := &recordingHook{}
	m.OnCommit(h.commit)
	fire(t, m, "a")
	require.Len(t, h.commits, 1)
	assert.Equal(t, []string{"x1 --a--> y1", "x2 --a--> y2"}, takenNames(h.commits[0].Taken))
}

func TestATransitionNameIsInTheDiagramAndTheListing(t *testing.T) {
	def := define(t, named())
	assert.Contains(t, def.Mermaid(), "A --> B : dispatch: go")
	assert.Contains(t, def.Describe(), "dispatch: on go -> B")
	plain := define(t, counter())
	assert.NotContains(t, plain.Mermaid(), "dispatch")
	assert.Contains(t, plain.Describe(), "on go -> B")

	s := named()
	s.Transitions[2].Name = "quiet"
	d := define(t, s)
	assert.Contains(t, d.Describe(), "quiet: on drop (ignore)")
	assert.Contains(t, d.Mermaid(ShowIgnores()), "A --> A : quiet: drop (ignore)")
	assert.NotContains(t, d.Mermaid(), "quiet", "ignores are left out by default")
}

// scaled is a machine of n leaves in a ring, one transition each, so a
// mistake in any row has to be named to be found.
func scaled(n int) *tspec {
	s := &tspec{Root: "Root", States: []tstate{comp("Root", "", "s0")}}
	for i := range n {
		s.States = append(s.States, leaf(fmt.Sprintf("s%d", i), "Root"))
		s.Transitions = append(s.Transitions, ttrans{From: fmt.Sprintf("s%d", i), On: "next", To: fmt.Sprintf("s%d", (i+1)%n)})
	}
	return s
}

func TestDefineErrorsAtScaleNameTheirRow(t *testing.T) {
	s := scaled(100)
	s.Transitions[7].To = "nowhere"
	s.Transitions[42].Do = []tact{{Name: "no fn"}}
	s.Transitions[93].Type = Internal // an Internal one with a To
	_, err := Define(s)
	require.ErrorIs(t, err, ErrInvalidSpec)

	lines := strings.Split(strings.TrimPrefix(err.Error(), ErrInvalidSpec.Error()+": "), "\n")
	want := map[string]string{
		"transition 7 (s7 --next--> nowhere)":    "isn't a state",
		"transition 42 (s42 --next--> s43)":      "has no function",
		"transition 93 (s93 --next--> internal)": "no To",
	}
	require.Len(t, lines, 3, "one line per problem, and no noise from the 97 good rows: %v", lines)
	for row, text := range want {
		var n int
		for _, l := range lines {
			if strings.HasPrefix(l, row) {
				n++
				assert.Contains(t, l, text)
			}
		}
		assert.GreaterOrEqual(t, n, 1, "a line names %s", row)
	}
	for _, l := range lines {
		assert.NotContains(t, l, "transition 1 ", "good rows are not mentioned")
		assert.True(t, strings.HasPrefix(l, "transition "), "each line leads with its row: %q", l)
	}
}

func TestANameWithALineBreakIsRejected(t *testing.T) {
	s := base()
	s.Transitions[0].Name = "first\nsecond"
	_, err := Define(s)
	require.ErrorIs(t, err, ErrInvalidSpec)
	assert.ErrorContains(t, err, "line break")
}
