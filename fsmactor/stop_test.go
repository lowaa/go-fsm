package fsmactor

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-fsm"
)

func tick(arg string) event { return event{k: kTick, arg: arg} }

func TestStopATimer(t *testing.T) {
	r := newRig(t).run()
	p := r.a.work.After(5*time.Second, tick("a"))
	assert.True(t, p.Stop())
	assert.Empty(t, r.clock.Pending(), "the clock's timer is stopped")
	assert.Zero(t, len(r.a.work.timers), "and not tracked")
	assert.False(t, p.Stop(), "a second Stop")
	r.clock.Advance(time.Minute)
	none(t, r.published, "a stopped timer's event")
}

func TestStopAfterTheTimerFired(t *testing.T) {
	r := newRig(t).run()
	p := r.a.work.After(time.Second, tick("a"))
	r.clock.Advance(time.Second)
	assert.Equal(t, []string{"tick:a"}, r.next().log)
	assert.False(t, p.Stop())
}

// A Stop that loses the race with the timer going off says so, and the
// event still comes: the machine's guard against a stale timeout is what
// makes that harmless.
func TestStopLosesTheRace(t *testing.T) {
	r := newRig(t).run()
	p := r.a.work.After(time.Second, tick("a"))
	ft := r.clock.Last()
	ft.Stop() // the clock has begun the call, so its own Stop fails
	assert.False(t, p.Stop())
	ft.Deliver()
	assert.Equal(t, []string{"tick:a"}, r.next().log)
}

func TestStopALater(t *testing.T) {
	r := newRig(t).run()
	ran := make(chan struct{}, 1)
	p := r.a.work.Later(time.Second, func(context.Context, fsm.View[st], *tctx, *workT) { ran <- struct{}{} })
	assert.True(t, p.Stop())
	r.clock.Advance(time.Minute)
	r.sync()
	none(t, ran, "a stopped Later")
}

func TestStopAfterClose(t *testing.T) {
	r := newRig(t).run()
	armed := r.a.work.After(time.Second, tick("a"))
	require.NoError(t, r.close())
	assert.False(t, armed.Stop(), "Close stopped it already")
	assert.False(t, r.a.work.After(time.Second, tick("b")).Stop(), "nothing is armed after Close")
}

func withBackoff(p *RetryPolicy) option {
	return func(_ *rig, c *config, _ *tctx) { c.Retry = p }
}

// Each refusal in a row waits longer, up to Max, and an event that goes
// through starts the next outage from After again.
func TestRetryBacksOff(t *testing.T) {
	r := newRig(t, withBackoff(&RetryPolicy{After: time.Second, Factor: 2, Max: 3 * time.Second})).run()
	r.store.refuseNext("a", 4)
	r.post(note("a"))
	r.next()
	for _, want := range []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second} {
		require.Equal(t, []time.Duration{want}, r.clock.Pending())
		r.clock.Advance(want)
		r.next()
	}
	r.committed("a")
	assert.Empty(t, r.clock.Pending())

	r.store.refuseNext("b", 1)
	r.post(note("b"))
	r.next()
	assert.Equal(t, []time.Duration{time.Second}, r.clock.Pending(), "a new outage starts short")
	r.clock.Advance(time.Second)
	r.next()
	r.committed("a", "b")
}

func TestRetryWithoutAFactorIsFixed(t *testing.T) {
	for _, factor := range []float64{0, 0.5, 1} {
		r := newRig(t, withBackoff(&RetryPolicy{After: time.Second, Factor: factor})).run()
		r.store.refuseNext("a", 3)
		r.post(note("a"))
		r.next()
		for range 3 {
			require.Equal(t, []time.Duration{time.Second}, r.clock.Pending(), "factor %v", factor)
			r.clock.Advance(time.Second)
			r.next()
		}
		r.committed("a")
	}
}

func TestRetryWaitDoesntOverflow(t *testing.T) {
	a := &actorT{cfg: config{Retry: &RetryPolicy{After: time.Duration(1) << 62, Factor: 4}}}
	assert.Equal(t, time.Duration(1)<<62, a.nextRetryWait())
	assert.Equal(t, time.Duration(1<<63-1), a.nextRetryWait(), "capped at the largest wait, not wrapped negative")
}

func TestStopAZeroPending(t *testing.T) {
	var p Pending
	assert.False(t, p.Stop())
	var np *Pending
	assert.False(t, np.Stop())
}

func TestRetryWaits(t *testing.T) {
	waits := func(p *RetryPolicy, n int) []time.Duration {
		a := &actorT{cfg: config{Retry: p}}
		out := make([]time.Duration, n)
		for i := range out {
			out[i] = a.nextRetryWait()
		}
		return out
	}
	assert.Equal(t, []time.Duration{1, 1, 2, 3, 5, 7}, waits(&RetryPolicy{After: 1, Factor: 1.5}, 6),
		"a tiny After still grows, as each wait comes from the count")
	assert.Equal(t, []time.Duration{time.Second, time.Second}, waits(&RetryPolicy{After: 2 * time.Second, Factor: 2, Max: time.Second}, 2),
		"Max caps the first wait too")
	assert.Equal(t, []time.Duration{0, 0}, waits(&RetryPolicy{After: -time.Second, Factor: 2}, 2), "a negative After is 0")
}

// A raised event's refusal backs off like any other.
func TestRetryBacksOffForARaisedEvent(t *testing.T) {
	r := newRig(t, withBackoff(&RetryPolicy{After: time.Second, Factor: 2})).run()
	r.store.refuseNext("x+", 2)
	res := r.call(context.Background(), callOf(kChain, "x"))
	r.next()
	require.Equal(t, []time.Duration{time.Second}, r.clock.Pending())
	r.clock.Advance(time.Second)
	r.next()
	require.Equal(t, []time.Duration{2 * time.Second}, r.clock.Pending())
	r.clock.Advance(2 * time.Second)
	require.NoError(t, recv(t, res, "reply").err)
	r.committed("x", "x+")
}

// When a retry's first held event goes through and the next is refused, the
// refusals aren't in a row: the wait starts from After again.
func TestRetryWaitResetsWithinAHeldBatch(t *testing.T) {
	r := newRig(t, withBackoff(&RetryPolicy{After: time.Second, Factor: 2})).run()
	r.store.refuseNext("a", 2)
	r.post(note("a"))
	r.next()
	r.post(note("b"))
	r.clock.Advance(time.Second)
	r.next()
	require.Equal(t, []time.Duration{2 * time.Second}, r.clock.Pending(), "a again, in a row")
	r.store.refuseNext("b", 1)
	r.clock.Advance(2 * time.Second)
	r.next() // a goes through
	r.next() // b is refused
	assert.Equal(t, []time.Duration{time.Second}, r.clock.Pending())
	r.clock.Advance(time.Second)
	r.next()
	r.committed("a", "b")
}
