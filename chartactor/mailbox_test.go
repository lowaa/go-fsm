package chartactor

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

// A bounded mailbox fails fast when full, and drops nothing to make room.
func TestBoundedMailbox(t *testing.T) {
	r := newRig(t, withMailbox(2)).run()
	r.post(event{k: kSpawn, job: "work"})
	r.next()
	j := r.nextJob("work")
	r.block()

	ctx := context.Background()
	r.post(note("a"))
	r.post(note("b"))
	require.ErrorIs(t, r.a.Post(ctx, note("c")), ErrMailboxFull)
	_, err := r.a.Call(ctx, callOf(kNote, "c"))
	require.ErrorIs(t, err, ErrMailboxFull)
	require.ErrorIs(t, r.a.Inspect(ctx, func(statechart.View[st], *tctx) {}), ErrMailboxFull)
	assert.Zero(t, r.openCalls())

	// The actor's own events aren't refused for room.
	j.succeed(note("outcome"))

	r.unblock()
	for range 4 { // the block, a, b and the outcome
		r.next()
	}
	r.committed("a", "b", "outcome")
}

func TestUnboundedMailbox(t *testing.T) {
	r := newRig(t).run()
	r.block()
	var want []string
	for i := range 1000 {
		arg := fmt.Sprint(i)
		r.post(note(arg))
		want = append(want, arg)
	}
	r.unblock()
	r.sync()
	r.committed(want...)
}

// A Runner may Post from the actor's own goroutine: the mailbox never blocks.
func TestRunnerPostsFromTheActor(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kRelay, arg: "relayed"})
	require.NoError(t, recv(t, r.runner.posted, "relay's Post"))
	r.next()
	assert.Equal(t, []string{"relayed"}, r.next().log)
}

// With the mailbox full, it fails fast instead.
func TestRunnerPostsToAFullMailbox(t *testing.T) {
	r := newRig(t, withMailbox(1)).run()
	r.post(event{k: kRelay, arg: "relayed", job: "block first"})
	recv(t, r.runner.blocked, "block")
	r.post(note("filler"))
	r.unblock()
	require.ErrorIs(t, recv(t, r.runner.posted, "relay's Post"), ErrMailboxFull)
	r.next()
	assert.Equal(t, []string{"filler"}, r.next().log)
}
