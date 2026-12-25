package chartactor

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGoPostsItsOutcome(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kSpawn, job: "work"})
	r.next()
	j := r.nextJob("work")
	j.succeed(note("outcome"))
	assert.Equal(t, []string{"outcome"}, r.next().log)
	recv(t, j.returned, "work returned")
}

func TestGoWithoutAnOutcome(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kSpawn, job: "work"})
	r.next()
	j := r.nextJob("work")
	j.end()
	recv(t, j.returned, "work returned")
	r.sync()
	none(t, r.published, "publish")
}

// Scoped work is cancelled when its state is exited, and not before.
func TestScopedWorkCancelledOnExit(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kBegin, job: "scoped"})
	r.next()
	j := r.nextJob("scoped")

	r.post(note("still busy"))
	r.next()
	r.sync()
	none(t, j.ctx.Done(), "cancel while busy")

	r.post(event{k: kFinish})
	recv(t, j.ctx.Done(), "cancel on exit")
	recv(t, j.returned, "work returned")
}

// The cancel on exit doesn't need an AfterEvent, after which the actor checks
// the scopes again. Nothing is queued behind the exit, as an Inspect would
// check them too.
func TestScopedWorkCancelledOnExitWithoutAfterEvent(t *testing.T) {
	r := newRig(t, func(_ *rig, c *config, _ *tctx) { c.AfterEvent = nil })
	startRun(r)
	r.post(event{k: kBegin, job: "scoped"})
	j := r.nextJob("scoped")
	r.sync()
	none(t, j.ctx.Done(), "cancel while busy")

	r.post(event{k: kFinish})
	recv(t, j.ctx.Done(), "cancel on exit")
	recv(t, j.returned, "work returned")
}

// Cleanup through AfterScope starts only once the scope's work has returned,
// even when that work ignores its cancellation for a while. It runs in a
// synctest bubble: synctest.Wait returns only once every goroutine in it is
// durably blocked, so a cleanup that started early would certainly have
// reached the runner's jobs channel by then.
func TestAfterScopeWaitsForTheScopesWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t).run()
		r.post(event{k: kBegin, job: "stubborn add"})
		r.next()
		work := r.nextJob("stubborn add")

		r.post(event{k: kFinish, job: "remove"})
		r.next()
		recv(t, work.ctx.Done(), "cancel on exit")
		synctest.Wait()
		none(t, r.runner.jobs, "cleanup while the work runs")

		work.succeed(note("late add"))
		cleanup := r.nextJob("remove")
		assert.Equal(t, []string{"start stubborn add", "return stubborn add", "start remove"}, r.runner.history())
		// The work's outcome is posted before the cleanup can start.
		assert.Equal(t, []string{"late add"}, r.next().log)
		cleanup.succeed(note("removed"))
		assert.Equal(t, []string{"late add", "removed"}, r.next().log)
	})
}

func TestAfterScopeWithNothingRunningStartsAtOnce(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kBegin})
	r.next()
	r.post(event{k: kFinish, job: "cleanup"})
	r.nextJob("cleanup").end()
}

// Work GoScoped starts after an AfterScope call isn't waited for: cleanup of
// the scope's last time doesn't wait for its next.
func TestAfterScopeDoesntWaitForLaterWork(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kBegin, job: "stubborn first"})
	r.next()
	first := r.nextJob("stubborn first")

	r.post(event{k: kFinish, job: "cleanup"})
	r.next()
	r.post(event{k: kBegin, job: "stubborn second"})
	r.next()
	second := r.nextJob("stubborn second")

	first.end()
	r.nextJob("cleanup").end()
	second.end()
}

func TestTimers(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kArm, d: 5 * time.Second, arg: "a"})
	r.next()
	assert.Equal(t, []time.Duration{5 * time.Second}, r.clock.Pending())

	r.clock.Advance(5 * time.Second)
	assert.Equal(t, []string{"tick:a"}, r.next().log)
	assert.Empty(t, r.clock.Pending())

	// A timer still armed at Close is stopped, and one that fires anyway, as
	// its Stop lost the race, posts nothing.
	r.post(event{k: kArm, d: time.Second, arg: "b"})
	r.next()
	require.NoError(t, r.close())
	assert.Empty(t, r.clock.Pending())
	r.clock.Last().Deliver()
	r.clock.Advance(time.Minute)
	none(t, r.published, "publish")
}

// Nothing starts once the actor is closed.
func TestWorkAfterClose(t *testing.T) {
	r := newRig(t).run()
	require.NoError(t, r.close())
	w := r.a.work
	ran := func(context.Context) (event, bool) {
		t.Error("work ran after Close")
		return event{}, false
	}
	w.Go(ran)
	w.GoScoped(busy, ran)
	w.AfterScope([]st{busy}, ran)
	w.After(time.Second, note("never"))
	assert.Zero(t, w.count())
	assert.Empty(t, r.clock.Pending())
}

// AfterScope cleanup that was waiting when Close came still runs, once the
// work has returned. Its context isn't cancelled with the actor's, so the
// cleanup can still do its I/O, but it ends when Close's ctx does.
func TestAfterScopeOwedAtClose(t *testing.T) {
	r := newRig(t).run()
	r.post(event{k: kBegin, job: "stubborn add"})
	r.next()
	work := r.nextJob("stubborn add")
	r.post(event{k: kFinish, job: "stubborn remove"})
	r.next()

	ctx, cancel := context.WithCancel(context.Background())
	closed := make(chan error, 1)
	go func() { closed <- r.a.Close(ctx) }()
	r.a.work.mu.Lock()
	actx := r.a.work.ctx
	r.a.work.mu.Unlock()
	recv(t, actx.Done(), "the actor's context cancelled by Close")
	work.end()
	cleanup := r.nextJob("stubborn remove")
	require.NoError(t, cleanup.ctx.Err(), "owed cleanup can still do its work")

	cancel()
	require.ErrorIs(t, recv(t, closed, "Close"), ErrCloseTimeout)
	recv(t, cleanup.ctx.Done(), "the cleanup's context ended with Close's")
	cleanup.end()
	recv(t, r.a.Done(), "Done")
}

// The default clock is the real one. A timer of no duration needs no wait.
func TestRealClockByDefault(t *testing.T) {
	r := newRig(t, func(_ *rig, c *config, _ *tctx) { c.Clock = nil }).run()
	r.post(event{k: kArm, arg: "now"})
	r.next()
	assert.Equal(t, []string{"tick:now"}, r.next().log)
}

// Without a Runner, replies are still routed, and other effects dropped.
func TestNoRunner(t *testing.T) {
	r := newRig(t, func(_ *rig, c *config, _ *tctx) { c.Runner = nil }).run()
	v, err := r.a.Call(context.Background(), callOf(kAsk, "x"))
	require.NoError(t, err)
	assert.Equal(t, "re:x", v)
	r.post(event{k: kSpawn, job: "never"})
	r.sync()
	none(t, r.runner.jobs, "job")
}
