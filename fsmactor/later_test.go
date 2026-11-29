package fsmactor

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-fsm"
)

// AfterEvent gets a Work: the owner schedules its own work there, such as a
// rewrite after a backoff when its commit hook couldn't save.
func TestAfterEventSchedulesALater(t *testing.T) {
	r := newRig(t)
	ran := make(chan []string, 4)
	r.after = func(_ context.Context, _ fsm.View[st], c *tctx, w *workT) {
		if slices.Equal(c.log, []string{"dirty"}) {
			w.Later(time.Second, func(_ context.Context, v fsm.View[st], c *tctx, _ *workT) {
				assert.Equal(t, []st{idle}, v.Configuration())
				ran <- slices.Clone(c.log)
			})
		}
	}
	r.run()
	r.post(note("dirty"))
	r.next()
	assert.Equal(t, []time.Duration{time.Second}, r.clock.Pending())
	none(t, ran, "Later before it's due")

	r.clock.Advance(time.Second)
	assert.Equal(t, []string{"dirty"}, recv(t, ran, "Later"))
	r.sync()
	none(t, r.published, "AfterEvent for a Later, which isn't an event")
}

// AfterEvent runs before the call's default reply, so a caller that reads
// the status after its Call sees its own event.
func TestAfterEventBeforeTheDefaultReply(t *testing.T) {
	r := newRig(t)
	entered, gate := make(chan struct{}), make(chan struct{})
	r.after = func(_ context.Context, _ fsm.View[st], c *tctx, _ *workT) {
		if slices.Equal(c.log, []string{"a"}) {
			close(entered)
			<-gate
		}
	}
	r.run()
	q, err := r.a.send(context.Background(), callOf(kNote, "a"), nil)
	require.NoError(t, err)
	recv(t, entered, "AfterEvent")
	none(t, q.replies, "reply before AfterEvent")
	close(gate)
	v, err := q.wait(context.Background())
	require.NoError(t, err)
	assert.Nil(t, v)
	assert.Equal(t, []string{"a"}, r.status().log)
}

// A Later runs on the actor's goroutine, between events and in order with
// them: due while the actor is busy, it waits for the event in hand, and
// runs before events posted after it fell due.
func TestLaterRunsOnTheActorBetweenEvents(t *testing.T) {
	r := newRig(t)
	order := make(chan string, 16)
	r.after = func(_ context.Context, _ fsm.View[st], c *tctx, _ *workT) {
		if len(c.log) > 0 {
			order <- "event " + c.log[len(c.log)-1]
		}
	}
	r.run()
	g := make(chan int64, 1)
	r.a.work.Later(time.Second, func(context.Context, fsm.View[st], *tctx, *workT) {
		g <- goroutineID()
		order <- "later"
	})

	r.block()
	r.post(note("a"))
	r.clock.Advance(time.Second)
	r.post(note("b"))
	none(t, order, "Later while an event is in hand")
	r.unblock()

	for _, want := range []string{"event a", "later", "event b"} {
		assert.Equal(t, want, recv(t, order, want))
	}
	assert.Equal(t, r.actorG.Load(), recv(t, g, "Later's goroutine"), "the actor's goroutine")
}

// A Later never runs after Close: not one still armed, not one whose Stop
// lost the race, and not one queued behind the event in hand, which Close
// drops with the mailbox. (The loop taking one just as Close cancels the
// actor's context is a narrower window, which no test stages.)
func TestLaterNeverAfterClose(t *testing.T) {
	r := newRig(t).run()
	ran := make(chan struct{}, 4)
	fn := func(context.Context, fsm.View[st], *tctx, *workT) { ran <- struct{}{} }
	r.a.work.Later(time.Minute, fn)
	armed := r.clock.Last()

	r.block()
	r.a.work.Later(time.Second, fn)
	r.clock.Advance(time.Second) // queued behind the block
	// A Close with its ctx already done shuts the actor down and returns at
	// once, while the event is still in hand.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, r.a.Close(ctx), ErrCloseTimeout)
	r.unblock()
	recv(t, r.a.Done(), "Done")

	assert.Empty(t, r.clock.Pending())
	armed.Deliver()
	r.clock.Advance(time.Hour)
	none(t, ran, "Later after Close")
	r.a.work.Later(0, fn)
	assert.Empty(t, r.clock.Pending(), "a Later armed after Close")
}

// A Later that re-arms itself, as a backoff does, stops at Close.
func TestLaterBackoffStopsAtClose(t *testing.T) {
	r := newRig(t).run()
	tries := make(chan time.Duration, 8)
	var retry func(d time.Duration) func(context.Context, fsm.View[st], *tctx, *workT)
	retry = func(d time.Duration) func(context.Context, fsm.View[st], *tctx, *workT) {
		return func(_ context.Context, _ fsm.View[st], _ *tctx, w *workT) {
			w.Later(2*d, retry(2*d))
			tries <- d
		}
	}
	r.a.work.Later(time.Second, retry(time.Second))
	for _, d := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		r.clock.Advance(d)
		assert.Equal(t, d, recv(t, tries, "try"))
	}
	assert.Equal(t, []time.Duration{8 * time.Second}, r.clock.Pending())

	require.NoError(t, r.close())
	assert.Empty(t, r.clock.Pending())
	r.clock.Advance(time.Hour)
	none(t, tries, "try after Close")
}
