package chartactor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

// Regression tests for delivering replies after their step's effects: each
// scenario is one where a reply decided in the step must still reach its
// caller, though something else could act on the call before delivery.
// They came from a review's probes of the first version of the change.

const (
	pReplyDefer     kind = iota + 100 // defer, reply, block
	pReplyChain                       // reply, block, raise note arg+"+"
	pPanic                            // reply, then AfterEvent panics
	pReplyThenDefer                   // reply, then defer
	pHold                             // defer, keep id
	pAnswerBlock                      // reply to the kept id, block
)

func replyOrderDef(t *testing.T) *statechart.Definition[st, kind, event, *tctx, any] {
	t.Helper()
	def, err := statechart.Define(&statechart.Spec[st, kind, event, *tctx, any]{
		Root: root,
		States: []statechart.StateSpec[st, event, *tctx, any]{
			{ID: root, Type: statechart.Composite, Initial: idle},
			{ID: idle, Parent: root},
			{ID: busy, Parent: root},
		},
		Transitions: []trans{
			internal(kNote, "log", logArg),
			{From: idle, On: kBegin, To: busy},
			{From: busy, On: kQuit, To: idle, Do: do("unwind", func(c *tctx, ev event, _ outT) {})},
			internal(pReplyDefer, "rd", func(_ *tctx, ev event, o outT) {
				o.Emit(deferFx{id: ev.id})
				o.Emit(replyFx{id: ev.id, value: "v"})
				o.Emit(blockFx{})
			}),
			internal(pReplyChain, "rc", func(c *tctx, ev event, o outT) {
				c.log = append(c.log, ev.arg)
				o.Emit(replyFx{id: ev.id, value: "v"})
				o.Emit(blockFx{})
				o.Raise(note(ev.arg + "+"))
			}),
			internal(pPanic, "pp", func(c *tctx, ev event, o outT) {
				c.log = append(c.log, "panic")
				o.Emit(replyFx{id: ev.id, value: "v"})
			}),
			internal(pHold, "h", func(c *tctx, ev event, o outT) {
				c.pending = ev.id
				o.Emit(deferFx{id: ev.id})
			}),
			internal(pAnswerBlock, "ab", func(c *tctx, ev event, o outT) {
				o.Emit(replyFx{id: c.pending, value: "v"})
				o.Emit(blockFx{})
			}),
			internal(pReplyThenDefer, "rtd", func(c *tctx, ev event, o outT) {
				c.log = append(c.log, ev.arg)
				o.Emit(replyFx{id: ev.id, value: "v"})
				o.Emit(deferFx{id: ev.id})
			}),
		},
	})
	require.NoError(t, err)
	return def
}

func withReplyOrder(r *rig, c *config, x *tctx) {
	m := replyOrderDef(r.t).New(x, nil)
	m.OnCommit(r.store.commit)
	c.Machine = m
}

// A deferral and a reply in the same Fire, then Stop while the Runner runs:
// the reply still answers the call.
func TestReplyOrderReplyAndDeferralWithStop(t *testing.T) {
	r := newRig(t, withReplyOrder).run()
	res := r.call(context.Background(), callOf(pReplyDefer, "p1"))
	recv(t, r.runner.blocked, "block")
	r.a.Stop()
	r.unblock()
	got := recv(t, res, "answer")
	assert.NoError(t, got.err)
	assert.Equal(t, "v", got.value)
}

// A committed microstep replies and a raised one is refused, with Retry
// set, then Stop while the Runner runs: the committed reply stands.
func TestReplyOrderHeldReplyWithStop(t *testing.T) {
	r := newRig(t, withReplyOrder, withRetry(time.Second)).run()
	r.store.refuseNext("p2+", 1)
	res := r.call(context.Background(), callOf(pReplyChain, "p2"))
	recv(t, r.runner.blocked, "block")
	r.a.Stop()
	r.unblock()
	got := recv(t, res, "answer")
	assert.NoError(t, got.err)
	assert.Equal(t, "v", got.value)
}

// The same without Stop: the committed reply answers before the retry,
// and the retry gives no second answer.
func TestReplyOrderHeldReplyNoStop(t *testing.T) {
	r := newRig(t, withReplyOrder, withRetry(time.Second)).run()
	r.store.refuseNext("p2+", 1)
	res := r.call(context.Background(), callOf(pReplyChain, "p2"))
	recv(t, r.runner.blocked, "block")
	r.unblock()
	st := r.next()
	assert.True(t, st.held)
	got := recv(t, res, "answer before the retry")
	assert.Equal(t, "v", got.value)
	r.clock.Advance(time.Second)
	r.next()
	r.committed("p2", "p2+")
}

// runRecovering is run for an owner that recovers around Run: the panic that
// ended it comes on the channel.
func runRecovering(r *rig) <-chan any {
	r.t.Helper()
	ran := make(chan any, 1)
	go func() {
		defer func() { ran <- recover() }()
		_ = r.a.Run(context.Background())
	}()
	r.next()
	return ran
}

// AfterEvent panics and the owner recovers around Run: the reply already
// decided still reaches its caller, rather than leaving it to its deadline.
func TestReplyOrderPanicInAfterEvent(t *testing.T) {
	r := newRig(t, withReplyOrder)
	r.after = func(_ context.Context, _ statechart.View[st], c *tctx, _ *workT) {
		if len(c.log) > 0 && c.log[len(c.log)-1] == "panic" {
			c.log = append(c.log, "panicked")
			panic("owner bug")
		}
	}
	ran := runRecovering(r)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	res := r.call(ctx, callOf(pPanic, "p3"))
	assert.Equal(t, "owner bug", recv(t, ran, "the panic"))
	got := recv(t, res, "answer")
	assert.NoError(t, got.err)
	assert.Equal(t, "v", got.value)
}

// The caller gives up during the Fire, which replies and then defers: the
// deferral is of an answered call, so no Abandoned event is posted.
func TestReplyOrderReplyThenDeferAbandoned(t *testing.T) {
	r := newRig(t, withReplyOrder, withAbandoned(quitOnAbandon)).run()
	ctx, cancel := context.WithCancel(context.Background())
	resc := make(chan (<-chan callResult), 1)
	gaveUp := make(chan callResult, 1)
	r.store.onCommit = func(arg string) {
		if arg == "p4" {
			res := <-resc
			cancel()
			gaveUp <- <-res
		}
	}
	resc <- r.call(ctx, callOf(pReplyThenDefer, "p4"))
	got := recv(t, gaveUp, "give up")
	assert.ErrorIs(t, got.err, ErrAbandoned)
	r.next()
	r.sync()
	select {
	case e := <-r.errs:
		t.Fatalf("Abandoned posted for a call the step replied to: %v %v", e.ev, e.err)
	default:
	}
}

// A call deferred earlier, answered by a later event's step, then Stop
// while that step's Runner runs: the reply still answers it.
func TestReplyOrderDeferredOtherCallWithStop(t *testing.T) {
	r := newRig(t, withReplyOrder).run()
	res := r.call(context.Background(), callOf(pHold, "h"))
	r.next()
	r.post(event{k: pAnswerBlock, arg: "ab"})
	recv(t, r.runner.blocked, "block")
	r.a.Stop()
	r.unblock()
	got := recv(t, res, "answer")
	assert.NoError(t, got.err)
	assert.Equal(t, "v", got.value)
}

type panicFx struct{}

type panicRunner struct{ inner *fakeRunner }

func (p panicRunner) Run(ctx context.Context, f any, s *stepT) {
	if _, ok := f.(panicFx); ok {
		panic("runner bug")
	}
	p.inner.Run(ctx, f, s)
}

const (
	qReplyPanic kind = iota + 200
	qReplyBlock
	qPanic // no reply, and the Runner panics
	qDeferPanic
)

func runnerPanicDef(t *testing.T) *statechart.Definition[st, kind, event, *tctx, any] {
	t.Helper()
	def, err := statechart.Define(&statechart.Spec[st, kind, event, *tctx, any]{
		Root: root,
		States: []statechart.StateSpec[st, event, *tctx, any]{
			{ID: root, Type: statechart.Composite, Initial: idle},
			{ID: idle, Parent: root},
			{ID: busy, Parent: root},
		},
		Transitions: []trans{
			internal(kNote, "log", logArg),
			{From: idle, On: kBegin, To: busy},
			internal(qReplyPanic, "rp", func(_ *tctx, ev event, o outT) {
				o.Emit(replyFx{id: ev.id, value: "v"})
				o.Emit(panicFx{})
			}),
			internal(qPanic, "p", func(_ *tctx, _ event, o outT) { o.Emit(panicFx{}) }),
			internal(qDeferPanic, "dp", func(_ *tctx, ev event, o outT) {
				o.Emit(deferFx{id: ev.id})
				o.Emit(panicFx{})
			}),
			internal(qReplyBlock, "rb", func(_ *tctx, ev event, o outT) {
				o.Emit(replyFx{id: ev.id, value: "v"})
				o.Emit(blockFx{})
			}),
		},
	})
	require.NoError(t, err)
	return def
}

func withRunnerPanic(r *rig, c *config, x *tctx) {
	m := runnerPanicDef(r.t).New(x, nil)
	m.OnCommit(r.store.commit)
	c.Machine = m
	c.Runner = panicRunner{inner: r.runner}
}

// The Runner panics after a reply, and the owner recovers around Run: the
// decided reply still reaches its caller, as the delivery was set up before
// the Runner ran.
func TestReplyOrderRunnerPanic(t *testing.T) {
	r := newRig(t, withRunnerPanic)
	ran := runRecovering(r)
	res := r.call(context.Background(), callOf(qReplyPanic, "q1"))
	assert.Equal(t, "runner bug", recv(t, ran, "the panic"))
	got := recv(t, res, "the answer, after the panic")
	require.NoError(t, got.err)
	assert.Equal(t, "v", got.value)
}

// Something of the owner's panics while a call with no reply decided is in
// hand, and the owner recovers around Run: the call is answered ErrDropped,
// rather than left waiting on an actor that is gone.
func TestPanicDropsTheCallInHand(t *testing.T) {
	panicOn := func(arg string) func(string) {
		return func(got string) {
			if got == arg {
				panic("hook bug")
			}
		}
	}
	tests := []struct {
		name  string
		k     kind
		setup func(r *rig)
		want  string
	}{
		{name: "the Runner", k: qPanic, want: "runner bug"},
		{name: "the Runner, the call deferred", k: qDeferPanic, want: "runner bug"},
		{name: "the Runner, after Stop", k: qPanic, want: "runner bug", setup: func(r *rig) {
			r.store.onCommit = func(arg string) {
				if arg == "x" {
					r.a.Stop()
				}
			}
		}},
		{name: "the commit hook, inside Fire", k: kNote, want: "hook bug", setup: func(r *rig) {
			r.store.onCommit = panicOn("x")
		}},
		{name: "AfterEvent", k: kNote, want: "hook bug", setup: func(r *rig) {
			r.after = func(_ context.Context, _ statechart.View[st], c *tctx, _ *workT) {
				if len(c.log) > 0 {
					panic("hook bug")
				}
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, withRunnerPanic)
			if tt.setup != nil {
				tt.setup(r)
			}
			ran := runRecovering(r)
			res := r.call(context.Background(), callOf(tt.k, "x"))
			assert.Equal(t, tt.want, recv(t, ran, "the panic"))
			got := recv(t, res, "the answer, after the panic")
			require.ErrorIs(t, got.err, ErrDropped)
			assert.Zero(t, r.openCalls())
		})
	}
}

// The same for an Inspect whose own function panics.
func TestPanicDropsTheInspectInHand(t *testing.T) {
	r := newRig(t, withRunnerPanic)
	ran := runRecovering(r)
	res := r.inspect(context.Background(), func(statechart.View[st], *tctx) { panic("inspect bug") })
	assert.Equal(t, "inspect bug", recv(t, ran, "the panic"))
	require.ErrorIs(t, recv(t, res, "the answer, after the panic"), ErrDropped)
}

// A caller whose ctx ends while its step's Runner runs stops waiting, though
// its reply is decided: ctx bounds the wait, as Call says. (That no
// Abandoned event follows is TestReplyOrderDeferredClaimedGiveUp's.)
func TestReplyOrderCtxBoundsTheWait(t *testing.T) {
	r := newRig(t, withRunnerPanic).run()
	ctx, cancel := context.WithCancel(context.Background())
	res := r.call(ctx, callOf(qReplyBlock, "q2"))
	recv(t, r.runner.blocked, "block")
	cancel()
	got := recv(t, res, "the caller giving up, with the Runner still blocked")
	assert.ErrorIs(t, got.err, ErrAbandoned)
	r.unblock()
}

type badReplyFx struct{}

func (badReplyFx) Reply() (CallID, any, error) { panic("bad Reply") }

const (
	rReplyBad    kind = iota + 300 // reply, then a Replier whose Reply panics
	rTwice                         // two replies to the same call
	rDefer                         // idle->busy, defer, keep id
	rAnswerBlock                   // reply to kept id, block
)

func claimedDef(t *testing.T) *statechart.Definition[st, kind, event, *tctx, any] {
	t.Helper()
	def, err := statechart.Define(&statechart.Spec[st, kind, event, *tctx, any]{
		Root: root,
		States: []statechart.StateSpec[st, event, *tctx, any]{
			{ID: root, Type: statechart.Composite, Initial: idle},
			{ID: idle, Parent: root},
			{ID: busy, Parent: root},
		},
		Transitions: []trans{
			internal(kNote, "log", logArg),
			{From: idle, On: rDefer, To: busy, Do: do("d", func(c *tctx, ev event, o outT) {
				c.pending = ev.id
				o.Emit(deferFx{id: ev.id})
			})},
			{From: busy, On: kQuit, To: idle, Do: do("q", func(c *tctx, ev event, _ outT) { c.log = append(c.log, "quit") })},
			internal(rReplyBad, "rb", func(_ *tctx, ev event, o outT) {
				o.Emit(replyFx{id: ev.id, value: "v"})
				o.Emit(badReplyFx{})
			}),
			internal(rTwice, "tw", func(_ *tctx, ev event, o outT) {
				o.Emit(replyFx{id: ev.id, value: "first"})
				o.Emit(replyFx{id: ev.id, value: "second"})
			}),
			internal(rAnswerBlock, "ab", func(c *tctx, ev event, o outT) {
				o.Emit(replyFx{id: c.pending, value: "v"})
				o.Emit(blockFx{})
			}),
		},
	})
	require.NoError(t, err)
	return def
}

func withClaimed(r *rig, c *config, x *tctx) {
	m := claimedDef(r.t).New(x, nil)
	m.OnCommit(r.store.commit)
	c.Machine = m
}

// A Replier's Reply panics after an earlier reply was claimed, and the
// owner recovers: the claimed reply still reaches its caller.
func TestReplyOrderReplyPanics(t *testing.T) {
	r := newRig(t, withClaimed)
	ran := runRecovering(r)
	res := r.call(context.Background(), callOf(rReplyBad, "r1"))
	assert.Equal(t, "bad Reply", recv(t, ran, "the panic"))
	got := recv(t, res, "the answer, after the panic")
	require.NoError(t, got.err)
	assert.Equal(t, "v", got.value)
}

// A deferred call is claimed by a later step, and its caller gives up while
// that step's Runner blocks: ErrAbandoned, and no Abandoned event, as the
// call was answered.
func TestReplyOrderDeferredClaimedGiveUp(t *testing.T) {
	r := newRig(t, withClaimed, withAbandoned(quitOnAbandon)).run()
	ctx, cancel := context.WithCancel(context.Background())
	res := r.call(ctx, callOf(rDefer, "d"))
	r.next()
	r.post(event{k: rAnswerBlock, arg: "ab"})
	recv(t, r.runner.blocked, "block")
	cancel()
	got := recv(t, res, "give up")
	assert.ErrorIs(t, got.err, ErrAbandoned)
	r.unblock()
	r.next()
	r.sync()
	assert.NotContains(t, r.status().log, "quit")
	assert.Equal(t, []st{busy}, r.status().config)
}

// Close while a deferred, claimed call waits for delivery: the reply
// stands.
func TestReplyOrderCloseWhileClaimed(t *testing.T) {
	r := newRig(t, withClaimed).run()
	res := r.call(context.Background(), callOf(rDefer, "d"))
	r.next()
	r.post(event{k: rAnswerBlock, arg: "ab"})
	recv(t, r.runner.blocked, "block")
	done := make(chan error, 1)
	go func() { done <- r.close() }()
	none(t, res, "answer before delivery")
	r.unblock()
	got := recv(t, res, "answer")
	assert.Equal(t, "v", got.value, "err %v", got.err)
	require.NoError(t, recv(t, done, "close"))
}

// Two replies to one call: the first wins.
func TestReplyOrderTwice(t *testing.T) {
	r := newRig(t, withClaimed).run()
	got := recv(t, r.call(context.Background(), callOf(rTwice, "t")), "answer")
	assert.Equal(t, "first", got.value)
}
