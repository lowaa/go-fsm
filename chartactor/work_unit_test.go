package chartactor

import (
	"context"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

// bareWork is a Work with no actor, for orderings an actor's fakes can't
// stage: a post the test holds up, a timer call that blocks.
type bareWork struct {
	w      *workT
	clock  *fakeClock
	cancel context.CancelFunc
}

func newBareWork(t *testing.T, post func(event)) *bareWork {
	t.Helper()
	b := &bareWork{clock: &fakeClock{}}
	b.w = newWork(b.clock, post, func(func(context.Context, statechart.View[st], *tctx)) {})
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	b.w.start(ctx) // counts as the loop, which close then ends
	t.Cleanup(cancel)
	return b
}

func (b *bareWork) close() {
	b.cancel()
	b.w.close()
	b.w.exit()
}

// The work's outcome is posted before its scope counts it as returned, so
// the cleanup's own event can never overtake it. Deterministic: the post
// checks, on the work's own goroutine, whether the scope already counts the
// job as returned, so program order decides it, not scheduling.
func TestOutcomePostedBeforeTheScopeReleasesTheJob(t *testing.T) {
	var job *scopedJob
	posted := make(chan struct{})
	b := newBareWork(t, func(event) {
		select {
		case <-job.done:
			t.Error("the scope released its job before the outcome was posted")
		default:
		}
		close(posted)
	})
	captured := make(chan struct{})
	b.w.GoScoped(busy, func(context.Context) (event, bool) {
		<-captured
		return note("work"), true
	})
	b.w.mu.Lock()
	job = b.w.scopes[busy][0]
	b.w.mu.Unlock()
	close(captured)
	recv(t, posted, "the outcome")
	recv(t, job.done, "the job returned")
	b.close()
	recv(t, b.w.done, "done")
}

// Done waits for a timer call that had begun when Close came, and a timer
// whose Stop lost the race calls nothing after Close.
func TestTimerCallsAndClose(t *testing.T) {
	b := newBareWork(t, func(event) {})
	inside, release := make(chan struct{}), make(chan struct{})
	b.w.later(time.Second, func() {
		close(inside)
		<-release
	})
	b.w.later(time.Minute, func() { t.Error("a stopped timer called after Close") })
	stopped := b.clock.Last()
	go b.clock.Advance(time.Second)
	recv(t, inside, "timer call")

	b.close()
	stopped.Deliver()
	none(t, b.w.done, "done with a timer call running")
	close(release)
	recv(t, b.w.done, "done")
	assert.Zero(t, b.w.count())
}

// Scoped work that exits through runtime.Goexit, as a failing assertion in
// test work does, still counts as returned, so its cleanup isn't stranded.
func TestScopedWorkExitingByGoexit(t *testing.T) {
	b := newBareWork(t, func(event) {})
	b.w.GoScoped(busy, func(context.Context) (event, bool) {
		runtime.Goexit()
		return event{}, false
	})
	started := make(chan struct{})
	b.w.AfterScope([]st{busy}, func(context.Context) (event, bool) {
		close(started)
		return event{}, false
	})
	recv(t, started, "cleanup")
	b.close()
	recv(t, b.w.done, "done")
}

// AfterScope over several scopes waits for the work of each, whichever
// returns last. In a synctest bubble, so a cleanup that started early would
// have closed started by the time synctest.Wait returns.
func TestAfterScopeWaitsForEveryScope(t *testing.T) {
	for _, last := range []st{busy, idle} {
		t.Run(map[st]string{busy: "busy last", idle: "idle last"}[last], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newBareWork(t, func(event) {})
				release := map[st]chan struct{}{busy: make(chan struct{}), idle: make(chan struct{})}
				for _, s := range []st{busy, idle} {
					b.w.GoScoped(s, func(context.Context) (event, bool) {
						<-release[s]
						return event{}, false
					})
				}
				started := make(chan struct{})
				b.w.AfterScope([]st{busy, idle}, func(context.Context) (event, bool) {
					close(started)
					return event{}, false
				})
				first := idle
				if last == idle {
					first = busy
				}
				close(release[first])
				synctest.Wait()
				none(t, started, "cleanup with one scope's work still running")
				close(release[last])
				recv(t, started, "cleanup")
				b.close()
				recv(t, b.w.done, "done")
			})
		})
	}
}

// A scoped job's context is released once the job has returned, though its
// scope is still active: otherwise each job would leave one registered on the
// actor's context for the actor's life.
func TestScopedContextReleasedOnceTheJobReturns(t *testing.T) {
	b := newBareWork(t, func(event) {})
	started, release := make(chan context.Context, 1), make(chan struct{})
	b.w.GoScoped(busy, func(ctx context.Context) (event, bool) {
		started <- ctx
		<-release
		return event{}, false
	})
	ctx := recv(t, started, "the job")
	b.w.mu.Lock()
	job := b.w.scopes[busy][0]
	b.w.mu.Unlock()
	require.NoError(t, ctx.Err(), "while the job runs")
	close(release)
	recv(t, job.done, "the job returned")
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	b.close()
	recv(t, b.w.done, "done")
}
