package connsup

import (
	"context"
	"testing"
	"time"

	"github.com/lowaa/go-fsm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	connectT   = testPolicy.ConnectTimeout
	pingT      = testPolicy.PingTimeout
	heartbeatT = testPolicy.Heartbeat
)

func connectingAfter(failures int) Status {
	return Status{Phase: PhaseConnecting, Failures: failures}
}

func waitingAfter(failures int) Status {
	return Status{Phase: PhaseWaiting, Failures: failures}
}

func TestHappyPath(t *testing.T) {
	r := newRig(t, false)
	r.status(Status{Phase: PhaseStopped})

	r.sup.Start()
	r.expect(KindStart)
	r.status(connectingAfter(0))
	r.pending(connectT)

	call := r.nextDial()
	assert.Equal(t, "example:1", call.addr)
	conn := newFakeConn()
	call.succeed(conn)
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected})
	r.pending(heartbeatT)

	for range 2 {
		r.advance(heartbeatT, KindTimeout)
		r.pending(pingT)
		recv(t, conn.pings, "ping").succeed()
		r.expect(KindPinged)
		r.pending(heartbeatT)
		r.status(Status{Phase: PhaseConnected})
	}
	assert.False(t, conn.closed())
}

func TestDialFailureThenSuccess(t *testing.T) {
	r := newRig(t, false)
	r.sup.Start()
	r.expect(KindStart)

	r.nextDial().fail(errBoom)
	r.expect(KindDialFailed)
	r.status(waitingAfter(1))
	r.pending(time.Second)

	r.advance(time.Second, KindTimeout)
	r.status(connectingAfter(1))
	conn := newFakeConn()
	r.nextDial().succeed(conn)
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected})
	assert.False(t, conn.closed())
}

func TestRepeatedFailuresBackOffThenGiveUp(t *testing.T) {
	r := newRig(t, false)
	r.sup.Start()
	r.expect(KindStart)

	// The cap is 4s, so the fourth wait stays at 4s instead of 8s.
	for i, wait := range []time.Duration{1, 2, 4, 4} {
		wait *= time.Second
		r.nextDial().fail(errBoom)
		r.expect(KindDialFailed)
		r.status(waitingAfter(i + 1))
		r.pending(wait)
		r.advance(wait, KindTimeout)
		r.status(connectingAfter(i + 1))
	}

	r.nextDial().fail(errBoom)
	r.expect(KindDialFailed)
	r.status(Status{Phase: PhaseGaveUp, Failures: 5})
	r.pending()

	// Start is the way out of GaveUp, with a clean count.
	r.sup.Start()
	r.expect(KindStart)
	r.status(connectingAfter(0))
	r.pending(connectT)
}

func TestConnectTimeoutMakesLateDialStale(t *testing.T) {
	r := newRig(t, false)
	r.sup.Start()
	r.expect(KindStart)
	first := r.nextDial()

	r.advance(connectT, KindTimeout)
	r.status(waitingAfter(1))
	r.advance(time.Second, KindTimeout)
	r.status(connectingAfter(1))
	second := r.nextDial()

	// Attempt 1 finally connects, while attempt 2 is in flight.
	late := newFakeConn()
	first.succeed(late)
	r.expect(KindDialled)
	r.status(connectingAfter(1))
	assert.True(t, late.closedOnce(), "the stale connection is closed")
	r.pending(connectT)

	live := newFakeConn()
	second.succeed(live)
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected})
	assert.False(t, live.closed())
	assert.True(t, late.closedOnce())
}

func TestLateDialWhileWaitingIsClosed(t *testing.T) {
	r := newRig(t, false)
	r.sup.Start()
	r.expect(KindStart)
	call := r.nextDial()
	r.advance(connectT, KindTimeout)

	late := newFakeConn()
	call.succeed(late)
	r.expect(KindDialled)
	r.status(waitingAfter(1))
	assert.True(t, late.closedOnce())
	r.pending(time.Second)
}

func TestPingFailureRetries(t *testing.T) {
	r := newRig(t, false)
	conn := r.connect()
	r.advance(heartbeatT, KindTimeout)

	recv(t, conn.pings, "ping").fail(errBoom)
	r.expect(KindPingFailed)
	r.status(waitingAfter(1))
	assert.True(t, conn.closedOnce())
	r.pending(time.Second)

	r.advance(time.Second, KindTimeout)
	next := newFakeConn()
	r.nextDial().succeed(next)
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected}) // the failure count starts over
}

func TestPingTimeoutRetriesAndLatePingIsIgnored(t *testing.T) {
	r := newRig(t, false)
	conn := r.connect()
	r.advance(heartbeatT, KindTimeout)
	slow := recv(t, conn.pings, "ping")

	r.advance(pingT, KindTimeout)
	r.status(waitingAfter(1))
	assert.True(t, conn.closedOnce())

	slow.succeed()
	r.expect(KindPinged)
	r.status(waitingAfter(1))
	r.pending(time.Second)
}

func TestStopFromEveryState(t *testing.T) {
	tests := []struct {
		name string
		to   func(r *rig) (late func())
	}{
		{"connecting", func(r *rig) func() {
			r.sup.Start()
			r.expect(KindStart)
			call := r.nextDial()
			return func() {
				c := newFakeConn()
				call.succeed(c)
				r.expect(KindDialled)
				assert.True(t, c.closedOnce(), "a connection that arrives after Stop is closed")
			}
		}},
		{"waiting", func(r *rig) func() {
			r.sup.Start()
			r.expect(KindStart)
			r.nextDial().fail(errBoom)
			r.expect(KindDialFailed)
			return nil
		}},
		{"healthy", func(r *rig) func() {
			conn := r.connect()
			return func() { assert.True(t, conn.closedOnce()) }
		}},
		{"pinging", func(r *rig) func() {
			conn := r.connect()
			r.advance(heartbeatT, KindTimeout)
			recv(t, conn.pings, "ping")
			return func() { assert.True(t, conn.closedOnce()) }
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, false)
			after := tc.to(r)

			r.sup.Stop()
			r.expect(KindStop)
			r.phase(PhaseStopped)
			r.pending()
			if after != nil {
				after()
			}
			r.pending()
		})
	}
}

func TestStopWhenStoppedIsIgnored(t *testing.T) {
	r := newRig(t, false)
	r.sup.Stop()
	r.expect(KindStop)
	r.status(Status{Phase: PhaseStopped})
}

// A timer that fires after the machine stopped it, because Stop lost the race,
// delivers a Timeout whose Gen is out of date.
func TestStaleTimeoutIsIgnored(t *testing.T) {
	r := newRig(t, false)
	r.sup.Start()
	r.expect(KindStart)
	oldConnect := r.clock.Last()
	first := r.nextDial()

	r.advance(connectT, KindTimeout)
	r.advance(time.Second, KindTimeout)
	second := r.nextDial()
	r.status(connectingAfter(1))
	r.pending(connectT)

	oldConnect.Deliver()
	r.expect(KindTimeout)
	r.status(connectingAfter(1))
	r.pending(connectT)

	// The same goes for a timer that has nothing to do in this state.
	r.sup.post(Timeout{Timer: TimerHeartbeat, Gen: 1})
	r.expect(KindTimeout)
	r.status(connectingAfter(1))

	first.fail(errBoom)
	r.expect(KindDialFailed)
	r.status(connectingAfter(1)) // attempt 1's failure is stale too
	second.succeed(newFakeConn())
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected})
}

func TestStoreFailureIsRetriedOnceItRecovers(t *testing.T) {
	r := newRig(t, true)
	r.sup.Start()
	// The first step is the actor's own start, saving Stopped before Start
	// arrives; the failure is set only after it.
	r.expect(KindStart)
	assert.Equal(t, []Status{{Phase: PhaseStopped}, connectingAfter(0)}, r.store.Saved())

	r.store.failWith(errBoom)
	conn := newFakeConn()
	r.nextDial().succeed(conn)
	step := r.expect(KindDialled)
	require.ErrorIs(t, step.Err, fsm.ErrCommit)
	assert.ErrorIs(t, step.Err, errBoom)
	r.status(connectingAfter(0)) // the move was refused
	r.pending(testRetry, connectT)

	r.store.failWith(nil)
	r.advance(testRetry, KindDialled)
	r.status(Status{Phase: PhaseConnected})
	assert.Equal(t, Status{Phase: PhaseConnected}, r.store.Saved()[2])
	assert.False(t, conn.closed())
}

func TestUnchangedStatusIsNotSavedAgain(t *testing.T) {
	r := newRig(t, true)
	conn := r.connect()
	for range 3 {
		r.advance(heartbeatT, KindTimeout)
		recv(t, conn.pings, "ping").succeed()
		r.expect(KindPinged)
	}
	// Healthy and Pinging are both the connected phase.
	assert.Equal(t, []Status{{Phase: PhaseStopped}, connectingAfter(0), {Phase: PhaseConnected}}, r.store.Saved())
}

func TestCancelLeavesNothingRunning(t *testing.T) {
	r := newRig(t, false)
	conn := r.connect()
	r.advance(heartbeatT, KindTimeout)
	recv(t, conn.pings, "ping")

	r.cancel()
	r.shutDown(context.Canceled)
	assert.True(t, conn.closedOnce())
	assert.Zero(t, conn.inflight.Load())
}

func TestCloseLeavesNothingRunning(t *testing.T) {
	r := newRig(t, false)
	r.sup.Start()
	r.expect(KindStart)
	r.nextDial()

	r.sup.Close()
	r.shutDown(nil)
}

func TestRunTwice(t *testing.T) {
	r := newRig(t, false)
	r.sup.Start()
	r.expect(KindStart)
	assert.ErrorIs(t, r.sup.Run(t.Context()), ErrRunTwice)
}

func TestNewNeedsADialer(t *testing.T) {
	assert.Panics(t, func() { New(&Config{}) })
}

func TestStartFailsWhenTheStoreIsDown(t *testing.T) {
	st := &fakeStore{}
	st.failWith(errBoom)
	sup := New(&Config{Dialer: newFakeDialer(), Clock: &fakeClock{}, Store: st})
	assert.ErrorIs(t, sup.Run(t.Context()), fsm.ErrCommit)
}
