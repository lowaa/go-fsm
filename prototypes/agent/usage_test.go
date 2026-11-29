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

func newActor(def *definition, c *Ctx, st store) *actor {
	m := def.New(c)
	m.OnCommit(func(ctx context.Context, from, to *snapshot, ev Event) error {
		// A failed save aborts the microstep: no action has run.
		return st.Save(ctx, to)
	})
	return &actor{m: m, store: st}
}

func (a *actor) handle(ctx context.Context, ev Event) error {
	res, err := a.m.Fire(ctx, ev)
	// Effects of committed microsteps come back even alongside an error.
	for _, f := range res.Effects {
		switch f := f.(type) {
		case StopConversation:
			// Runs off the loop; posts Stopped or StopFailed back.
			_ = f
		case Deliver, Steer, NotifyUser:
		}
	}
	if err != nil {
		return fmt.Errorf("agent: %w", err)
	}
	return nil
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
	a := newActor(def, &Ctx{Ticket: TicketInProgress}, st)

	res, err := a.m.Fire(context.Background(), Drain{})
	require.NoError(t, err)
	assert.Equal(t, []Effect{StopConversation{Force: false}}, res.Effects)
	assert.True(t, a.m.Is(Draining))
	assert.True(t, a.m.Is(Starting), "the other regions don't move")
	assert.Len(t, st.saved, 1)

	require.NoError(t, a.handle(context.Background(), Tell{From: "user", Text: "status?"}))
}

func TestPrototypeDefinitionBuilds(t *testing.T) {
	_, err := Define()
	require.NoError(t, err)
}
