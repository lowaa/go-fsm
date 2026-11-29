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
