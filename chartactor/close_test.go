package chartactor

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

// afterClose checks what every closed actor does: refuse everything.
func (r *rig) afterClose() {
	r.t.Helper()
	ctx := context.Background()
	require.ErrorIs(r.t, r.a.Post(ctx, note("late")), ErrClosed)
	done, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(r.t, r.a.Post(done, note("late")), ErrClosed, "closed, whatever the ctx")
	_, err := r.a.Call(ctx, callOf(kNote, "late"))
	require.ErrorIs(r.t, err, ErrClosed)
	require.ErrorIs(r.t, r.a.Inspect(ctx, func(statechart.View[st], *tctx) {}), ErrClosed)
	assert.Zero(r.t, r.openCalls())
}

func TestCloseBeforeRun(t *testing.T) {
	r := newRig(t)
	require.NoError(t, r.close())
	recv(t, r.a.Done(), "Done")
	r.afterClose()

	// Run then starts nothing.
	require.NoError(t, r.a.Run(context.Background()))
	assert.Empty(t, r.store.log())
	none(t, r.published, "publish")
}

func TestCloseWhileIdle(t *testing.T) {
	r := newRig(t).run()
	require.NoError(t, r.close())
	require.NoError(t, recv(t, r.runDone, "end of Run"))
	r.ran = false
	recv(t, r.a.Done(), "Done")
	r.afterClose()
	require.NoError(t, r.close(), "Close twice")
}

// Close answers queued events at once; the event being handled finishes, and
// its call gets its reply.
func TestCloseWhileHandling(t *testing.T) {
	r := newRig(t).run()
	handling := r.call(context.Background(), callOf(kBlock, ""))
	recv(t, r.runner.blocked, "block")
	queued := r.call(context.Background(), callOf(kNote, "queued"))
	r.post(note("queued post"))
	inspected := r.inspect(context.Background(), func(statechart.View[st], *tctx) {})

	closed := make(chan error, 1)
	go func() { closed <- r.close() }()
	require.ErrorIs(t, recv(t, queued, "dropped call").err, ErrDropped)
	require.ErrorIs(t, recv(t, inspected, "dropped Inspect"), ErrDropped)
	none(t, closed, "Close before the handling ends")

	r.unblock()
	got := recv(t, handling, "reply to the event being handled")
	require.NoError(t, got.err)
	require.NoError(t, recv(t, closed, "Close"))
	r.committed()
	r.afterClose()
}

func TestCloseWithWorkInFlight(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kSpawn, job: "work"})
	j := r.nextJob("work")

	require.NoError(t, r.close())
	recv(t, j.ctx.Done(), "work cancelled")
	recv(t, j.returned, "work returned")
	r.afterClose()
}

func TestCloseAnswersDeferredCalls(t *testing.T) {
	r := newRig(t).run()
	res := r.call(context.Background(), callOf(kBegin, ""))
	r.next()

	require.NoError(t, r.close())
	require.ErrorIs(t, recv(t, res, "dropped deferred call").err, ErrDropped)
	r.afterClose()
}

// Close waits within its bound, then says how many are still running. Done
// closes only when the last straggler has returned.
func TestCloseTimeoutAndDoneAfterStragglers(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kSpawn, job: "stubborn one"})
	one := r.nextJob("stubborn one")
	r.post(event{k: kSpawn, job: "stubborn two"})
	two := r.nextJob("stubborn two")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := r.a.Close(ctx)
	require.ErrorIs(t, err, ErrCloseTimeout)
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, recv(t, r.runDone, "end of Run"))
	r.ran = false
	assert.Contains(t, err.Error(), "goroutines still running")
	assert.Equal(t, 2, r.a.work.count())

	one.end()
	recv(t, one.returned, "first straggler")
	none(t, r.a.Done(), "Done with a straggler left")
	two.end()
	recv(t, r.a.Done(), "Done")
}

func TestRunEndsWithItsContext(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.a.Run(ctx) }()
	r.next()
	cancel()
	require.ErrorIs(t, recv(t, done, "end of Run"), context.Canceled)
	recv(t, r.a.Done(), "Done")
	r.afterClose()
}

func TestRunTwice(t *testing.T) {
	r := newRig(t).run()
	require.ErrorIs(t, r.a.Run(context.Background()), errRunTwice)
}

func TestConcurrentClose(t *testing.T) {
	r := newRig(t).run()
	errs := make(chan error, 4)
	for range 4 {
		go func() { errs <- r.close() }()
	}
	for range 4 {
		require.NoError(t, recv(t, errs, "Close"))
	}
	r.afterClose()
}

// A start that leaves the machine unstarted ends Run, and closes the actor.
func TestRunFailsWhenTheMachineCantStart(t *testing.T) {
	r := newRig(t)
	r.store.refuseNext("start", 1)
	err := r.a.Run(context.Background())
	require.ErrorIs(t, err, statechart.ErrCommit)
	recv(t, r.a.Done(), "Done")
	r.afterClose()
}

// A raised event that fails during Start is OnError's, and the actor runs on.
func TestStartsRaisedEventFailing(t *testing.T) {
	r := newRig(t, func(_ *rig, _ *config, c *tctx) { c.raiseOnStart = true }).run()
	rep := recv(t, r.errs, "OnError")
	assert.Equal(t, "start", rep.ev.arg)
	require.ErrorIs(t, rep.err, statechart.ErrUnhandled)
	v, err := r.a.Call(context.Background(), callOf(kAsk, "still"))
	require.NoError(t, err)
	assert.Equal(t, "re:still", v)
}

// A restored machine has started: Run doesn't start it again.
func TestRunWithARestoredMachine(t *testing.T) {
	r := newRig(t, func(r *rig, cfg *config, c *tctx) {
		m, err := definition(t).Restore(c, &statechart.Snapshot[st]{Leaves: []st{busy}}, nil)
		require.NoError(t, err)
		m.OnCommit(r.store.commit)
		cfg.Machine = m
	})
	assert.Equal(t, []st{busy}, r.run().status().config)
	assert.Empty(t, r.store.log())
}

func TestNewWithoutAMachinePanics(t *testing.T) {
	assert.Panics(t, func() { New(&config{}) })
}

// Call, Close and Stop from inside: from AfterEvent, a Later and tracked
// work. Nothing hangs. A Call there is bounded by its ctx (from the actor's
// goroutine it can only be withdrawn); Close waits out its ctx, as it can't
// see its own goroutine return; Stop shuts down, and Done follows.
func TestReentrantCallsFromInside(t *testing.T) {
	type site struct {
		name string
		arm  func(r *rig, f func())
	}
	sites := []site{
		{"AfterEvent", func(r *rig, f func()) {
			var once sync.Once
			r.after = func(context.Context, statechart.View[st], *tctx, *workT) { once.Do(f) }
			r.run()
		}},
		{"Later", func(r *rig, f func()) {
			r.run()
			r.a.work.Later(0, func(context.Context, statechart.View[st], *tctx, *workT) { f() })
			r.clock.Advance(0)
		}},
		{"Go", func(r *rig, f func()) {
			r.run()
			r.a.work.Go(func(context.Context) (event, bool) { f(); return event{}, false })
		}},
	}
	short := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 20*time.Millisecond)
	}
	for _, s := range sites {
		t.Run(s.name+"/Call", func(t *testing.T) {
			r := newRig(t)
			got := make(chan error, 1)
			s.arm(r, func() {
				ctx, cancel := short()
				defer cancel()
				_, err := r.a.Call(ctx, callOf(kNote, "x"))
				got <- err
			})
			if err := recv(t, got, "Call's return"); s.name == "Go" {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, ErrWithdrawn)
			}
			r.sync()
		})
		t.Run(s.name+"/Close", func(t *testing.T) {
			r := newRig(t)
			got := make(chan error, 1)
			s.arm(r, func() {
				ctx, cancel := short()
				defer cancel()
				got <- r.a.Close(ctx)
			})
			assert.ErrorIs(t, recv(t, got, "Close's return"), ErrCloseTimeout)
			recv(t, r.a.Done(), "Done")
		})
		t.Run(s.name+"/Stop", func(t *testing.T) {
			r := newRig(t)
			s.arm(r, r.a.Stop)
			recv(t, r.a.Done(), "Done")
			r.afterClose()
		})
	}
}
