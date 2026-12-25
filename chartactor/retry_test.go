package chartactor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

const retryAfter = 500 * time.Millisecond

// A refused commit holds its event and everything behind it, and retries
// them in order.
func TestRefusedCommitIsHeldAndRetriedInOrder(t *testing.T) {
	r := newRig(t, withRetry(retryAfter)).run()
	r.store.refuseNext("a", 1)

	r.post(note("a"))
	r.next()
	assert.Equal(t, []time.Duration{retryAfter}, r.clock.Pending())
	r.post(note("b"))
	res := r.call(context.Background(), callOf(kNote, "c"))
	assert.Equal(t, 3, r.held())
	r.committed()

	r.clock.Advance(retryAfter)
	got := recv(t, res, "reply after the retry")
	require.NoError(t, got.err)
	r.committed("a", "b", "c")
	assert.Empty(t, r.clock.Pending())
	none(t, r.errs, "OnError")
}

func TestRetryRefusedAgain(t *testing.T) {
	r := newRig(t, withRetry(retryAfter)).run()
	r.store.refuseNext("a", 2)

	res := r.call(context.Background(), callOf(kNote, "a"))
	r.next()
	r.post(note("b"))

	r.clock.Advance(retryAfter)
	r.next()
	assert.Equal(t, []time.Duration{retryAfter}, r.clock.Pending(), "a second wait")
	none(t, res, "reply after a second refusal")
	assert.Equal(t, 2, r.held())
	r.committed()

	r.clock.Advance(retryAfter)
	require.NoError(t, recv(t, res, "reply").err)
	r.sync()
	r.committed("a", "b")
}

// When a raised event's commit is refused, the call goes with it: the
// microsteps before it stand, and the call is answered when it finally runs.
func TestRefusedRaisedEvent(t *testing.T) {
	r := newRig(t, withRetry(retryAfter)).run()
	r.store.refuseNext("x+", 1)

	res := r.call(context.Background(), callOf(kChain, "x"))
	assert.Equal(t, []string{"x"}, r.next().log)
	none(t, res, "reply while held")

	r.clock.Advance(retryAfter)
	require.NoError(t, recv(t, res, "reply").err)
	r.committed("x", "x+")
}

// Every raised event behind a refused one is held with it, and they are
// retried in the order they were raised, before what was posted since.
func TestRefusedRaisedEventsKeepTheirOrder(t *testing.T) {
	r := newRig(t, withRetry(retryAfter)).run()
	r.store.refuseNext("x1", 1)

	r.post(event{k: kPair, arg: "x"})
	require.True(t, r.next().held)
	r.post(note("later"))

	r.clock.Advance(retryAfter)
	r.sync()
	r.committed("x", "x1", "x2", "later")
}

// An event that arrives while others are held hasn't begun, so its caller can
// still withdraw it.
func TestWithdrawWhileHeld(t *testing.T) {
	r := newRig(t, withRetry(retryAfter)).run()
	r.store.refuseNext("a", 1)
	r.post(note("a"))
	r.next()

	ctx, cancel := context.WithCancel(context.Background())
	res := r.call(ctx, callOf(kNote, "withdrawn"))
	cancel()
	require.ErrorIs(t, recv(t, res, "withdrawn").err, ErrWithdrawn)

	r.clock.Advance(retryAfter)
	r.sync()
	r.committed("a")
}

func TestCloseWhileHeld(t *testing.T) {
	r := newRig(t, withRetry(retryAfter)).run()
	r.store.refuseNext("a", 1)
	refused := r.call(context.Background(), callOf(kNote, "a"))
	r.next()
	behind := r.call(context.Background(), callOf(kNote, "b"))

	require.NoError(t, r.close())
	require.ErrorIs(t, recv(t, refused, "refused call").err, ErrDropped)
	require.ErrorIs(t, recv(t, behind, "held call").err, ErrDropped)
	assert.Empty(t, r.clock.Pending())
}

// A commit refused while Close is under way can't be held: its call is
// dropped.
func TestRefusedDuringClose(t *testing.T) {
	r := newRig(t, withRetry(retryAfter)).run()
	r.store.refuseNext("a", 1)
	r.store.onRefuse = func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		assert.ErrorIs(t, r.a.Close(ctx), ErrCloseTimeout, "Close from the actor can't wait for it")
	}
	res := r.call(context.Background(), callOf(kNote, "a"))
	require.ErrorIs(t, recv(t, res, "refused call").err, ErrDropped)
	s := r.next()
	require.ErrorIs(t, s.err, statechart.ErrCommit)
	assert.False(t, s.held, "nothing will retry it")
}

// With no Retry, a refused commit is its call's reply, or OnError's for a
// Post, and the event is dropped.
func TestRefusedWithoutRetry(t *testing.T) {
	r := newRig(t).run()
	r.store.refuseNext("a", 1)
	_, err := r.a.Call(context.Background(), callOf(kNote, "a"))
	require.ErrorIs(t, err, statechart.ErrCommit)

	r.store.refuseNext("b", 1)
	r.post(note("b"))
	rep := recv(t, r.errs, "OnError")
	assert.Equal(t, "b", rep.ev.arg)
	require.ErrorIs(t, rep.err, statechart.ErrCommit)

	r.post(note("c"))
	r.sync()
	r.committed("c")
	assert.Empty(t, r.clock.Pending())
}

// A Post'ed event's other errors go to OnError too.
func TestOnErrorForAPost(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kFail})
	require.ErrorIs(t, recv(t, r.errs, "OnError").err, statechart.ErrUnhandled)
}
