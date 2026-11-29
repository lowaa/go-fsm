package agent

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-fsm/prototypes/fsm"
)

type snapshot = fsm.Snapshot[State]

type store interface {
	Save(ctx context.Context, snap *snapshot) error
}

// actor is the owner of one agent's machine: the only goroutine to call it.
type actor struct {
	m     *fsm.Machine[State, Kind, Event, *Ctx, Effect]
	store store
}

func newActor(ctx context.Context, def *definition, c *Ctx, st store) (*actor, error) {
	m := def.New(c, nil)
	m.OnCommit(func(ctx context.Context, c *fsm.Commit[State, Event, *Ctx]) error {
		// This owner refuses the move when the save fails: the microstep is
		// aborted, and its event comes back in Unprocessed. slop-bot would
		// rather mark the record dirty, rewrite it later and return nil.
		// It would compare c.After with the record it last wrote, to tell
		// whether the context needs writing too.
		return st.Save(ctx, c.To)
	})
	a := &actor{m: m, store: st}
	res, err := m.Start(ctx, Spawned{})
	a.run(res)
	if err != nil {
		return nil, fmt.Errorf("agent: start: %w", err)
	}
	return a, nil
}

func (a *actor) handle(ctx context.Context, ev Event) error {
	res, err := a.m.Fire(ctx, ev)
	// Effects of committed microsteps come back even alongside an error.
	a.run(res)
	if err != nil {
		// res.Unprocessed holds the events that weren't handled, in order:
		// requeue them at the front of the inbox, or drop them if the error
		// means the agent is finished.
		return fmt.Errorf("agent: %w", err)
	}
	return nil
}

func (a *actor) run(res *fsm.Result[Event, Effect]) {
	for _, f := range res.Effects {
		switch f := f.(type) {
		case StopConversation:
			// Runs off the loop; posts Stopped back when it has.
			_ = f
		case Deliver, Steer, NotifyUser:
		}
	}
}

type fakeStore struct{ saved []*snapshot }

func (f *fakeStore) Save(_ context.Context, s *snapshot) error {
	f.saved = append(f.saved, s)
	return nil
}

// The shape of a test of a definition: fire events, then assert on the
// configuration and on the effects as plain values.
func TestPrototypeDrainEmitsStop(t *testing.T) {
	t.Skip("prototype: there is no engine yet; this shows the shape of a test")

	def, err := Define()
	require.NoError(t, err)
	st := &fakeStore{}
	a, err := newActor(context.Background(), def, &Ctx{Ticket: TicketInProgress}, st)
	require.NoError(t, err)

	res, err := a.m.Fire(context.Background(), Drain{})
	require.NoError(t, err)
	assert.Equal(t, []Effect{StopConversation{Force: false}}, res.Effects)
	assert.True(t, a.m.Is(Draining))
	assert.True(t, a.m.Is(Starting), "the other regions don't move")
	assert.Len(t, st.saved, 2, "the start, then the drain")

	require.NoError(t, a.handle(context.Background(), Tell{From: "user", Text: "status?"}))
}

func TestPrototypeDefinitionBuilds(t *testing.T) {
	_, err := Define()
	require.NoError(t, err)
}

// The shape of what fsmtest.AssertDeepClone will check by reflection: a
// change to the clone must not reach the original.
func TestCtxCloneIsDeep(t *testing.T) {
	c := &Ctx{Ticket: TicketInProgress, OpenAsks: 1, Pending: []string{"a"}, Turns: 2}
	d := c.Clone()
	require.Equal(t, c, d)

	d.Pending[0] = "changed"
	d.Pending = append(d.Pending, "b")
	d.Turns++
	assert.Equal(t, &Ctx{Ticket: TicketInProgress, OpenAsks: 1, Pending: []string{"a"}, Turns: 2}, c)
}
