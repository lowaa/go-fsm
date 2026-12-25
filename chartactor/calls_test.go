package chartactor

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

func TestCallDefaultReply(t *testing.T) {
	r := newRig(t).run()

	v, err := r.a.Call(context.Background(), callOf(kNote, "a"))
	require.NoError(t, err)
	assert.Nil(t, v)

	// The default reply is the event's error from Fire.
	_, err = r.a.Call(context.Background(), callOf(kFail, ""))
	require.ErrorIs(t, err, statechart.ErrUnhandled)
	r.committed("a")
}

func TestCallExplicitReply(t *testing.T) {
	r := newRig(t).run()

	v, err := r.a.Call(context.Background(), callOf(kAsk, "x"))
	require.NoError(t, err)
	assert.Equal(t, "re:x", v)

	_, err = r.a.Call(context.Background(), callOf(kAsk, "boom"))
	require.ErrorIs(t, err, errAsk)
	assert.Zero(t, r.openCalls(), "answered calls are forgotten")
}

// A context restored from the store can still name a call of the actor
// before a restart. That id must never name a call of the new actor, or the
// stale deferred reply would reach an unrelated caller.
func TestRestoredCallIDDoesntMisrouteAReply(t *testing.T) {
	r := newRig(t, func(r *rig, cfg *config, _ *tctx) {
		r.randomIDs = true
		saved := &tctx{pending: 1} // the dead caller's id, saved by the commit hook
		m, err := definition(t).Restore(saved, &statechart.Snapshot[st]{Leaves: []st{busy}}, nil)
		require.NoError(t, err)
		m.OnCommit(r.store.commit)
		cfg.Machine = m
	}).run()
	r.block()
	r.post(event{k: kFinish, arg: "stale reply for the old caller"})
	res := r.call(context.Background(), callOf(kAsk, "new"))
	r.unblock()
	assert.Equal(t, "re:new", recv(t, res, "the new call's reply").value)
}

// Two actors' ids don't run in step, as they would from a fixed start.
func TestCallIDsStartAtRandom(t *testing.T) {
	a, b := newCalls(nil), newCalls(nil)
	ida, _ := a.add()
	idb, _ := b.add()
	assert.NotEqual(t, ida, idb)
	assert.NotZero(t, ida)
	c := newCalls(nil)
	c.last = ^CallID(0)
	id, _ := c.add()
	assert.Equal(t, CallID(1), id, "the ids wrap past zero")
}

// A caller giving up after its call was answered takes the answer.
func TestGiveUpAfterTheAnswer(t *testing.T) {
	c := newCalls(nil)
	id, replies := c.add()
	c.answer(id, "v", nil)
	assert.False(t, c.giveUp(id), "the answer came first")
	assert.Equal(t, "v", (<-replies).value)
}

// bothReady is how often the tests below wait with the answer there and ctx
// done. select picks one of the two at random, so this many tries miss the
// ctx's branch with a chance of 2^-100.
const bothReady = 100

// A Call whose ctx ends as its answer arrives returns the answer, whichever
// it sees first.
func TestCallTakesAnAnswerThatCameAsItGaveUp(t *testing.T) {
	c := newCalls(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range bothReady {
		id, replies := c.add()
		env := &envelope[event]{ctx: context.Background(), call: id}
		require.True(t, env.begin())
		c.answer(id, "v", errAsk)
		q := &queuedCall[event]{calls: c, env: env, replies: replies}
		v, err := q.wait(ctx)
		require.Equal(t, errAsk, err)
		require.Equal(t, "v", v)
	}
}

// The same for an Inspect.
func TestInspectTakesAnAnswerThatCameAsItGaveUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range bothReady {
		env := &envelope[event]{ctx: context.Background(), inspected: make(chan error, 1)}
		require.True(t, env.begin())
		env.inspected <- nil
		require.NoError(t, waitInspect(ctx, env))
	}
}

func TestReplyForUnknownCallIsDiscarded(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kAsk, id: 999, arg: "nobody"})
	r.sync()
	assert.Zero(t, r.openCalls())
}

// A Deferrer holds the default reply back until a later microstep's Replier.
func TestDeferredReply(t *testing.T) {
	r := newRig(t).run()

	res := r.call(context.Background(), callOf(kBegin, ""))
	r.next()
	r.sync()
	none(t, res, "reply before the finish")

	r.post(event{k: kFinish, arg: "done"})
	got := recv(t, res, "deferred reply")
	require.NoError(t, got.err)
	assert.Equal(t, "done", got.value)
}

// A caller who gives up before the actor begins the event withdraws it: it
// never runs.
func TestWithdrawnBeforeBegin(t *testing.T) {
	r := newRig(t).run()
	r.block()

	ctx, cancel := context.WithCancel(context.Background())
	res := r.call(ctx, callOf(kNote, "withdrawn call"))
	r.post(note("kept"))
	cancel()
	got := recv(t, res, "withdrawn call")
	require.ErrorIs(t, got.err, ErrWithdrawn)
	require.ErrorIs(t, got.err, context.Canceled)
	assert.NotErrorIs(t, got.err, ErrAbandoned)

	r.unblock()
	r.sync()
	r.committed("kept")
	assert.Zero(t, r.openCalls())
}

// A Post's ctx bounds only the queuing: once queued, its event runs although
// the ctx ends, as a handler's request ctx does when the handler returns. One
// whose ctx is done already isn't queued.
func TestPostIsNeverWithdrawn(t *testing.T) {
	r := newRig(t).run()
	r.block()

	ctx, cancel := context.WithCancel(context.Background())
	require.NoError(t, r.a.Post(ctx, note("posted")))
	cancel()
	require.ErrorIs(t, r.a.Post(ctx, note("too late")), context.Canceled)

	r.unblock()
	r.sync()
	r.committed("posted")
}

// A durable call's event is handled although its caller gave up: its cause
// is already stored.
func TestDurableIsNotWithdrawn(t *testing.T) {
	r := newRig(t).run()
	r.block()

	ctx, cancel := context.WithCancel(context.Background())
	r.post(note("durable post")) // a Post is never withdrawn anyway
	res := r.call(ctx, callOf(kNote, "durable call"), Durable())
	cancel()
	got := recv(t, res, "abandoned durable call")
	require.ErrorIs(t, got.err, ErrAbandoned)
	assert.NotErrorIs(t, got.err, ErrWithdrawn)

	r.unblock()
	r.sync()
	r.committed("durable post", "durable call")
	assert.Zero(t, r.openCalls())
}

// Once begun, the event runs on: the caller gets ErrAbandoned, and the
// reply that comes later is discarded.
func TestGiveUpAfterBegin(t *testing.T) {
	r := newRig(t).run()

	ctx, cancel := context.WithCancel(context.Background())
	res := r.call(ctx, callOf(kBlock, ""))
	recv(t, r.runner.blocked, "block")
	cancel()
	got := recv(t, res, "abandoned call")
	require.ErrorIs(t, got.err, ErrAbandoned)
	require.ErrorIs(t, got.err, context.Canceled)
	assert.NotErrorIs(t, got.err, ErrWithdrawn)

	r.unblock()
	r.sync()
	assert.Zero(t, r.openCalls())
}

func TestLateReplyIsDiscarded(t *testing.T) {
	r := newRig(t).run()

	ctx, cancel := context.WithCancel(context.Background())
	res := r.call(ctx, callOf(kBegin, ""))
	r.next()
	cancel()
	require.ErrorIs(t, recv(t, res, "abandoned call").err, ErrAbandoned)

	r.post(event{k: kFinish, arg: "late"})
	assert.Equal(t, []st{idle}, r.next().config)
	assert.Zero(t, r.openCalls())
}

// A deferred call whose caller gives up reaches the machine, as the event
// Config.Abandoned makes.
func TestAbandonedDeferredCallPostsItsEvent(t *testing.T) {
	r := newRig(t, withAbandoned(quitOnAbandon)).run()

	ctx, cancel := context.WithCancel(context.Background())
	res := r.call(ctx, callOf(kBegin, ""))
	assert.Equal(t, []st{busy}, r.next().config)
	cancel()
	require.ErrorIs(t, recv(t, res, "abandoned call").err, ErrAbandoned)

	s := r.next()
	assert.Equal(t, []st{idle}, s.config)
	assert.Equal(t, []string{"quit:1"}, s.log)
	assert.Zero(t, r.openCalls())
}

// The caller can give up first, while a durable call is still queued: the
// actor tells the machine once the event defers.
func TestAbandonedBeforeTheDeferral(t *testing.T) {
	r := newRig(t, withAbandoned(quitOnAbandon)).run()
	r.block()

	ctx, cancel := context.WithCancel(context.Background())
	res := r.call(ctx, callOf(kBegin, ""), Durable())
	cancel()
	require.ErrorIs(t, recv(t, res, "abandoned call").err, ErrAbandoned)

	r.unblock()
	r.next() // the block
	assert.Equal(t, []st{busy}, r.next().config)
	s := r.next()
	assert.Equal(t, []st{idle}, s.config)
	assert.Equal(t, []string{"quit:1"}, s.log)
}

func TestAbandonedCanDeclineToPost(t *testing.T) {
	r := newRig(t, withAbandoned(func(CallID) (event, bool) { return event{}, false })).run()

	ctx, cancel := context.WithCancel(context.Background())
	res := r.call(ctx, callOf(kBegin, ""))
	r.next()
	cancel()
	require.ErrorIs(t, recv(t, res, "abandoned call").err, ErrAbandoned)

	r.sync()
	none(t, r.published, "publish")
	require.NoError(t, r.a.Inspect(context.Background(), func(v statechart.View[st], _ *tctx) {
		assert.Equal(t, []st{busy}, v.Configuration())
	}))
}

func TestInspectWithdrawnAndAbandoned(t *testing.T) {
	r := newRig(t).run()
	r.block()

	ctx, cancel := context.WithCancel(context.Background())
	done := r.inspect(ctx, func(statechart.View[st], *tctx) { t.Error("withdrawn Inspect ran") })
	cancel()
	require.ErrorIs(t, recv(t, done, "withdrawn Inspect"), ErrWithdrawn)
	r.unblock()
	r.sync()

	ctx, cancel = context.WithCancel(context.Background())
	inside, release := make(chan struct{}), make(chan struct{})
	done = r.inspect(ctx, func(statechart.View[st], *tctx) {
		close(inside)
		<-release
	})
	recv(t, inside, "Inspect running")
	cancel()
	require.ErrorIs(t, recv(t, done, "abandoned Inspect"), ErrAbandoned)
	close(release)
	r.sync()
}

// A deferral the event in hand makes after Close can never be answered, so
// it is answered ErrDropped at once.
func TestDeferralAfterClose(t *testing.T) {
	r := newRig(t).run()
	r.store.onCommit = func(arg string) {
		if arg == "close" {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			assert.ErrorIs(t, r.a.Close(ctx), ErrCloseTimeout, "Close from the actor can't wait for it")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), failAfter)
	defer cancel()
	_, err := r.a.Call(ctx, callOf(kBegin, "close"))
	require.ErrorIs(t, err, ErrDropped)
}

// CallAs types the reply: the value asked for, the zero value for a reply
// with none, an error passed through, and a clear error for another type.
func TestCallAs(t *testing.T) {
	r := newRig(t).run()
	ctx := context.Background()

	got, err := CallAs[string](ctx, r.a, callOf(kAsk, "x"))
	require.NoError(t, err)
	assert.Equal(t, "re:x", got)

	n, err := CallAs[int](ctx, r.a, callOf(kNote, "a"))
	require.NoError(t, err, "the default reply has no value")
	assert.Zero(t, n)

	_, err = CallAs[string](ctx, r.a, callOf(kAsk, "boom"))
	require.ErrorIs(t, err, errAsk)

	_, err = CallAs[int](ctx, r.a, callOf(kAsk, "y"))
	require.ErrorIs(t, err, ErrReplyType)
	assert.Contains(t, err.Error(), "string, not int")

	_, err = CallAs[fmt.Stringer](ctx, r.a, callOf(kAsk, "z"))
	require.ErrorIs(t, err, ErrReplyType)
	assert.Contains(t, err.Error(), "string, not fmt.Stringer")
}

// A reply goes out last: the caller isn't answered until the step's other
// effects, emitted after the reply, have run, nor until AfterEvent has. The
// test reads the call's reply channel itself, so nothing races it.
func TestAReplyWaitsForItsStepsEffects(t *testing.T) {
	r := newRig(t)
	var armed atomic.Bool
	entered, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(gate) }) }
	// Cleanups run last-registered first, so a failed check opens the gate
	// before the rig's Close waits for the loop.
	r.after = func(context.Context, statechart.View[st], *tctx, *workT) {
		if armed.CompareAndSwap(true, false) {
			close(entered)
			<-gate
		}
	}
	r.run()
	t.Cleanup(open)
	q, err := r.a.send(context.Background(), callOf(kAsk, "then block"), nil)
	require.NoError(t, err)
	recv(t, r.runner.blocked, "the effect after the reply, running")
	none(t, q.replies, "the answer, while the step's effect runs")
	armed.Store(true)
	r.unblock()
	recv(t, entered, "AfterEvent")
	none(t, q.replies, "the answer, before AfterEvent is done")
	open()
	v, err := q.wait(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "re:then block", v)
}
