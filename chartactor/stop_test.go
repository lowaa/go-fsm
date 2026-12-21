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

// A Stop still wins when the clock has begun the call but the call hasn't
// reached the actor yet: the call finds itself stopped, and posts nothing.
func TestStopWinsWhileTheClockIsCalling(t *testing.T) {
	r := newRig(t).run()
	p := r.a.work.After(time.Second, tick("a"))
	ft := r.clock.Last()
	ft.Stop() // the clock has begun the call, so its own Stop fails
	assert.True(t, p.Stop())
	ft.Deliver()
	r.sync()
	none(t, r.published, "the stopped timer's event")
}

// Once the call has reached the actor, a Stop loses, says so, and the event
// comes: the machine's guard against a stale timeout makes that harmless.
func TestStopLosesTheRace(t *testing.T) {
	r := newRig(t).run()
	p := r.a.work.After(time.Second, tick("a"))
	r.clock.Advance(time.Second)
	assert.False(t, p.Stop())
	assert.Equal(t, []string{"tick:a"}, r.next().log)
}

func TestStopALater(t *testing.T) {
	r := newRig(t).run()
	ran := make(chan struct{}, 1)
	p := r.a.work.Later(time.Second, func(context.Context, statechart.View[st], *tctx, *workT) { ran <- struct{}{} })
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

// eagerClock calls f before AfterFunc returns, and its timers' Stop waits
// for a call that is running, as a fake clock may: the actor holds no lock
// across either, so neither deadlocks it.
type eagerClock struct{ mu sync.Mutex }

type eagerTimer struct{ c *eagerClock }

func (c *eagerClock) AfterFunc(_ time.Duration, f func()) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	f()
	return eagerTimer{c}
}

func (t eagerTimer) Stop() bool {
	t.c.mu.Lock() // waits for a running call
	defer t.c.mu.Unlock()
	return false
}

func TestAClockThatCallsAtOnce(t *testing.T) {
	r := newRig(t).run()
	r.a.work.clock = &eagerClock{}
	done := make(chan *Pending, 1)
	go func() { done <- r.a.work.After(0, tick("now")) }()
	select {
	case p := <-done:
		assert.Equal(t, []string{"tick:now"}, r.next().log)
		assert.False(t, p.Stop(), "it has been called")
	case <-time.After(10 * time.Second):
		t.Fatal("After deadlocked against a clock that calls at once")
	}
}

// blockingClock holds AfterFunc until released, and records its timers'
// Stops.
type blockingClock struct {
	entered, release chan struct{}
	stopped          chan struct{}
}

type blockingTimer struct{ c *blockingClock }

func (c *blockingClock) AfterFunc(time.Duration, func()) Timer {
	close(c.entered)
	<-c.release
	return blockingTimer{c}
}

func (t blockingTimer) Stop() bool { close(t.c.stopped); return true }

// A Close while a timer is being armed stops it once the clock returns, and
// Done waits for that: the actor is done with the clock when Done closes.
func TestCloseWhileArming(t *testing.T) {
	c := &blockingClock{entered: make(chan struct{}), release: make(chan struct{}), stopped: make(chan struct{})}
	w := newWork[st, event, *tctx](c, func(event) {}, nil)
	armed := make(chan *Pending)
	go func() { armed <- w.After(time.Second, tick("a")) }()
	<-c.entered
	w.close()
	select {
	case <-w.done:
		t.Fatal("Done closed while the clock was still arming")
	default:
	}
	close(c.release)
	p := <-armed
	recv(t, c.stopped, "the timer, stopped once armed")
	recv(t, w.done, "Done, once the clock is done with")
	assert.False(t, p.Stop(), "Close took it")
}
