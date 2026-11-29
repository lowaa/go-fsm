package fsmactor

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/lowaa/go-fsm"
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
	b.w = newWork(b.clock, post, func(func(context.Context, fsm.View[st], *tctx)) {})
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
// the cleanup's own event can never overtake it.
func TestOutcomePostedBeforeTheCleanupStarts(t *testing.T) {
	posted, release := make(chan event), make(chan struct{})
	b := newBareWork(t, func(ev event) {
		posted <- ev
		<-release
	})
	finish := make(chan struct{})
	b.w.GoScoped(busy, func(context.Context) (event, bool) {
		<-finish
		return note("work"), true
	})
	started := make(chan struct{}, 1)
	b.w.AfterScope(busy, func(context.Context) (event, bool) {
		started <- struct{}{}
		return event{}, false
	})

	close(finish)
	assert.Equal(t, "work", recv(t, posted, "the work's outcome").arg)
	// As in TestAfterScopeWaitsForTheScopesWork: a chance for a broken
	// ordering to show, never what the test relies on to pass.
	for range 100 {
		runtime.Gosched()
	}
	none(t, started, "cleanup before the outcome was posted")
	close(release)
	recv(t, started, "cleanup")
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
	b.w.AfterScope(busy, func(context.Context) (event, bool) {
		close(started)
		return event{}, false
	})
	recv(t, started, "cleanup")
	b.close()
	recv(t, b.w.done, "done")
}
