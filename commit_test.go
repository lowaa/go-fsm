package statechart

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingHook struct {
	commits []*Commit[string, ev, *tctx]
	fail    error
}

func (h *recordingHook) commit(_ context.Context, c *Commit[string, ev, *tctx]) error {
	if h.fail != nil {
		return h.fail
	}
	h.commits = append(h.commits, c)
	return nil
}

// counter is Root{A, B}: A -go-> B counting, A -tick-> internal counting,
// A -drop-> ignored.
func counter() *tspec {
	return &tspec{Root: "Root", States: []tstate{
		comp("Root", "", "A"), leaf("A", "Root"), leaf("B", "Root"),
	}, Transitions: []ttrans{
		{From: "A", On: "go", To: "B", Do: []tact{incAct()}, Emit: []string{"went"}},
		{From: "A", On: "tick", Type: Internal, Do: []tact{incAct()}},
		{From: "A", On: "drop", Type: Ignore},
		{From: "B", On: "back", To: "A"},
	}}
}

func TestTheCommitSeesTheMoveAndTheContext(t *testing.T) {
	m := start(t, counter())
	h := &recordingHook{}
	m.OnCommit(h.commit)
	fire(t, m, "go")
	require.Len(t, h.commits, 1)
	c := h.commits[0]
	assert.Equal(t, ev{kind: "go"}, c.Event)
	assert.Equal(t, []string{"A"}, c.From.Leaves)
	assert.Equal(t, []string{"B"}, c.To.Leaves)
	assert.Equal(t, 0, c.Before.N)
	assert.Equal(t, 1, c.After.N)
	assert.Same(t, c.After, m.Context(), "After becomes the live context")
}

func TestAFailedCommitChangesNothing(t *testing.T) {
	m := start(t, counter())
	before := m.Context()
	m.OnCommit((&recordingHook{fail: errors.New("disk full")}).commit)
	res, err := m.Fire(context.Background(), ev{kind: "go"})
	require.ErrorIs(t, err, ErrCommit)
	assert.ErrorContains(t, err, "disk full")
	assert.Equal(t, []string{"A"}, m.Configuration())
	assert.Same(t, before, m.Context())
	assert.Equal(t, 0, m.Context().N, "the actions ran on a copy, which was thrown away")
	assert.Empty(t, res.Effects, "no effect of an aborted microstep is returned")
	assert.Equal(t, []ev{{kind: "go"}}, res.Unprocessed)
}

func TestInternalTransitionsCommitAndIgnoresDont(t *testing.T) {
	m := start(t, counter())
	h := &recordingHook{}
	m.OnCommit(h.commit)
	fire(t, m, "tick")
	require.Len(t, h.commits, 1, "the context may have changed")
	assert.Equal(t, h.commits[0].From.Leaves, h.commits[0].To.Leaves)
	fire(t, m, "drop")
	assert.Len(t, h.commits, 1, "an ignore runs nothing")
}

func TestRaisedEventsRunToCompletion(t *testing.T) {
	s := counter()
	s.Transitions[0].Do = append(s.Transitions[0].Do, raiseAct("back"))
	m := start(t, s)
	res := fire(t, m, "go")
	assert.Equal(t, []string{"A"}, m.Configuration(), "go, then the raised back, both in one Fire")
	assert.Equal(t, []string{"went"}, res.Effects)
}

func TestAnErrorPartWayKeepsWhatCompleted(t *testing.T) {
	s := counter()
	s.Transitions[0].Do = append(s.Transitions[0].Do, raiseAct("nobody"), raiseAct("back"))
	m := start(t, s)
	res, err := m.Fire(context.Background(), ev{kind: "go"})
	require.ErrorIs(t, err, ErrUnhandled)
	assert.Equal(t, []string{"B"}, m.Configuration(), "go completed")
	assert.Equal(t, []string{"went"}, res.Effects, "its effects come back")
	assert.Equal(t, []ev{{kind: "nobody"}, {kind: "back"}}, res.Unprocessed)

	res = fire(t, m, "back")
	assert.Empty(t, res.Unprocessed, "the queue is empty after Fire")
}

func TestALivelockIsBounded(t *testing.T) {
	s := &tspec{Root: "Root", States: []tstate{comp("Root", "", "A"), leaf("A", "Root")}, Transitions: []ttrans{
		{From: "A", On: "loop", Type: Internal, Do: []tact{incAct(), raiseAct("loop")}},
	}}
	m := define(t, s).New(&tctx{}, &Options[string, ev]{MaxChain: 3})
	_, err := m.Start(context.Background(), ev{kind: "start"})
	require.NoError(t, err)
	res, err := m.Fire(context.Background(), ev{kind: "loop"})
	require.ErrorIs(t, err, ErrLivelock)
	assert.Equal(t, []ev{{kind: "loop"}}, res.Unprocessed)
	assert.Equal(t, 4, m.Context().N, "the fired event and 3 raised ones ran; the 4th raised one didn't")
}

func TestMisuseFromInsideTheMachine(t *testing.T) {
	var m *tmach
	var fireErr, startErr error
	var ctxPanicked bool
	s := counter()
	s.Transitions[1].Do = []tact{{Name: "misuse", Fn: func(ctx context.Context, _ *tctx, _ ev, _ tout) {
		_, fireErr = m.Fire(ctx, ev{kind: "go"})
		_, startErr = m.Start(ctx, ev{kind: "start"})
		func() {
			defer func() { ctxPanicked = recover() != nil }()
			_ = m.Context()
		}()
	}}}
	m = start(t, s)
	fire(t, m, "tick")
	assert.ErrorIs(t, fireErr, ErrReentrant)
	assert.ErrorIs(t, startErr, ErrReentrant)
	assert.True(t, ctxPanicked, "Context panics during Fire")
}

func TestAMachineStaysUsableAfterARecoveredPanic(t *testing.T) {
	s := counter()
	s.Transitions[1].Do = []tact{incAct(), {Name: "boom", Fn: func(context.Context, *tctx, ev, tout) { panic("bug") }}}
	m := start(t, s)
	assert.Panics(t, func() { _, _ = m.Fire(context.Background(), ev{kind: "tick"}) })
	assert.Equal(t, 0, m.Context().N, "the copy being worked on was dropped")
	fire(t, m, "go")
	assert.Equal(t, []string{"B"}, m.Configuration())
}

func TestCan(t *testing.T) {
	m := start(t, counter())
	assert.True(t, m.Can(ev{kind: "go"}))
	assert.True(t, m.Can(ev{kind: "drop"}), "an ignore handles it")
	assert.False(t, m.Can(ev{kind: "back"}))
	assert.Equal(t, []string{"A"}, m.Configuration(), "Can changes nothing")
	assert.Equal(t, 0, m.Context().N)
}

type recordingObserver struct {
	steps   [][]string
	dropped map[string]bool
	in      map[string][]string // the leaves each kind was dropped in
}

func (o *recordingObserver) Microstep(m *Microstep[string, ev]) {
	o.steps = append(o.steps, takenNames(m.Taken))
}
func (o *recordingObserver) Dropped(d *Drop[string, ev]) {
	o.dropped[d.Event.kind] = d.Unhandled
	if o.in != nil {
		o.in[d.Event.kind] = d.In.Leaves
	}
}

// takenNames is what Commit.Transitions was.
func takenNames(taken []Taken[string]) []string {
	out := make([]string, len(taken))
	for i, tk := range taken {
		out[i] = tk.Name
	}
	return out
}

func TestTheObserverSeesCommittedMicrosteps(t *testing.T) {
	obs := &recordingObserver{dropped: map[string]bool{}, in: map[string][]string{}}
	m := define(t, counter()).New(&tctx{}, &Options[string, ev]{Observer: obs})
	_, err := m.Start(context.Background(), ev{kind: "start"})
	require.NoError(t, err)
	fire(t, m, "go")
	_, _ = m.Fire(context.Background(), ev{kind: "nobody"})
	fire(t, m, "back")
	fire(t, m, "drop")
	assert.Equal(t, [][]string{{}, {"A --go--> B"}, {"B --back--> A"}}, obs.steps)
	assert.Equal(t, map[string]bool{"nobody": true, "drop": false}, obs.dropped)
	assert.Equal(t, map[string][]string{"nobody": {"B"}, "drop": {"A"}}, obs.in, "each where it was dropped")
}

// The hook and the observer each get snapshots of their own, which they may
// keep or change.
func TestTheHookAndTheObserverDontShareSnapshots(t *testing.T) {
	obs := &snapObserver{}
	m := define(t, counter()).New(&tctx{}, &Options[string, ev]{Observer: obs})
	m.OnCommit(func(_ context.Context, c *Commit[string, ev, *tctx]) error {
		c.From.Leaves = append(c.From.Leaves[:0], "changed")
		c.To.Leaves[0] = "changed"
		return nil
	})
	_, err := m.Start(context.Background(), ev{kind: "start"})
	require.NoError(t, err)
	fire(t, m, "go")
	require.Len(t, obs.to, 2)
	assert.Equal(t, []string{"A"}, obs.from[1].Leaves)
	assert.Equal(t, []string{"B"}, obs.to[1].Leaves)
	assert.Equal(t, []string{"B"}, m.Configuration())
}

// changingObserver records what it's told, then changes it, which mustn't
// reach the observers told after it.
type changingObserver struct {
	steps   []string
	dropped []string
}

func (o *changingObserver) Microstep(m *Microstep[string, ev]) {
	o.steps = append(o.steps, fmt.Sprintf("%v %v %v", m.Start, m.From.Leaves, takenNames(m.Taken)))
	m.To.Leaves[0], m.Start = "changed", !m.Start
	if len(m.Taken) > 0 {
		m.Taken[0].Name = "changed"
	}
}

func (o *changingObserver) Dropped(d *Drop[string, ev]) {
	o.dropped = append(o.dropped, fmt.Sprintf("%s %v %v", d.Event.kind, d.Unhandled, d.In.Leaves))
	d.In.Leaves[0] = "changed"
}

// Observers tells each in turn, nil ones left out, each a copy of its own.
func TestObserversTellsEach(t *testing.T) {
	a, b := &changingObserver{}, &changingObserver{}
	m := define(t, counter()).New(&tctx{}, &Options[string, ev]{Observer: Observers[string, ev](a, nil, b)})
	_, err := m.Start(context.Background(), ev{kind: "start"})
	require.NoError(t, err)
	fire(t, m, "go")
	_, _ = m.Fire(context.Background(), ev{kind: "nobody"})
	want := []string{"true [] []", "false [A] [A --go--> B]"}
	assert.Equal(t, want, a.steps)
	assert.Equal(t, want, b.steps, "unchanged by a")
	assert.Equal(t, []string{"nobody true [B]"}, a.dropped)
	assert.Equal(t, a.dropped, b.dropped)
	assert.Equal(t, []string{"B"}, m.Configuration())
}

// A copy of a move shares nothing with it, down to the branches, notes and
// history records.
func TestAMicrostepsCopySharesNothing(t *testing.T) {
	orig := &Microstep[string, ev]{
		Event: ev{kind: "go"},
		From:  &Snapshot[string]{Leaves: []string{"A"}, History: map[string][]string{"P": {"x"}}},
		To:    &Snapshot[string]{Leaves: []string{"B"}, History: map[string][]string{"P": {"y"}}},
		Taken: []Taken[string]{{Name: "t", Branches: []string{"b1"}}},
		Notes: []Note[string]{{Text: "n", Taken: 0}},
	}
	want := &Microstep[string, ev]{
		Event: ev{kind: "go"},
		From:  &Snapshot[string]{Leaves: []string{"A"}, History: map[string][]string{"P": {"x"}}},
		To:    &Snapshot[string]{Leaves: []string{"B"}, History: map[string][]string{"P": {"y"}}},
		Taken: []Taken[string]{{Name: "t", Branches: []string{"b1"}}},
		Notes: []Note[string]{{Text: "n", Taken: 0}},
	}
	c := orig.clone()
	assert.Equal(t, want, c)
	c.From.Leaves[0], c.To.Leaves[0] = "x", "x"
	c.From.History["P"][0], c.To.History["Q"] = "changed", []string{"x"}
	c.Taken[0].Name, c.Taken[0].Branches[0] = "x", "x"
	c.Notes[0].Text = "x"
	assert.Equal(t, want, orig)
	assert.Nil(t, (*Snapshot[string])(nil).clone())
}

func TestObserversOfNothingIsNoObserver(t *testing.T) {
	assert.Nil(t, Observers[string, ev]())
	assert.Nil(t, Observers[string, ev](nil, nil))
	one := &snapObserver{}
	assert.Same(t, one, Observers[string, ev](nil, one))
}
