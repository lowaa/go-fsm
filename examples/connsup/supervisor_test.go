package connsup

import (
	"context"
	"sync"
	"sync/atomic"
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
	r.dialer.stubborn.Store(true) // the answer arrives after the cancel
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
	r.dialer.stubborn.Store(true) // the answer arrives after the cancel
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
	conn.stubborn.Store(true) // the late answer arrives after the cancel
	t.Cleanup(conn.releaseAll)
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
			r.dialer.stubborn.Store(true) // a connection can still arrive after Stop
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

	// The timeout cancelled attempt 1, whose end the runner doesn't report.
	recv(t, first.returned, "end of the cancelled dial")
	r.sup.post(DialFailed{Attempt: 1, Err: errBoom})
	r.expect(KindDialFailed)
	r.status(connectingAfter(1)) // attempt 1's failure is stale too
	second.succeed(newFakeConn())
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected})
}

func TestStoreFailureIsRetriedOnceItRecovers(t *testing.T) {
	r := newRig(t, true)
	r.sup.Start()
	// The actor's own start saves Stopped before the Start event arrives, but
	// machine.Start isn't reported as a step: the first is Start's.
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

// The user's last request must be the machine's last event. A refused Start
// followed by a Stop must not end with the supervisor running, nor a refused
// Stop followed by a Start with it stopped.
func TestRefusedCommitKeepsEventsInOrder(t *testing.T) {
	refused := func(t *testing.T, s Step, kind Kind) {
		t.Helper()
		require.Equal(t, kind, s.Event.Kind())
		require.ErrorIs(t, s.Err, fsm.ErrCommit)
		assert.False(t, s.Held)
	}
	held := func(t *testing.T, s Step, kind Kind) {
		t.Helper()
		require.Equal(t, kind, s.Event.Kind())
		assert.True(t, s.Held, "%v waits behind the refused event", kind)
		assert.NoError(t, s.Err)
	}

	t.Run("a Stop behind a refused Start", func(t *testing.T) {
		r := newRig(t, true)
		r.sup.Stop() // the actor is up, and has saved Stopped
		r.expect(KindStop)
		r.store.failWith(errBoom)

		r.sup.Start()
		refused(t, r.expect(KindStart), KindStart)
		r.sup.Stop()
		held(t, r.expect(KindStop), KindStop)
		r.phase(PhaseStopped)
		r.pending(testRetry)

		// The Store is still down at the retry: the Stop stays behind.
		r.advance(testRetry)
		refused(t, r.expect(KindStart), KindStart)
		r.pending(testRetry)

		r.store.failWith(nil)
		r.advance(testRetry, KindStart, KindStop)
		r.phase(PhaseStopped)
		r.pending()
		assert.Equal(t, []Status{{Phase: PhaseStopped}, connectingAfter(0), {Phase: PhaseStopped}}, r.store.Saved())
	})

	t.Run("a Start behind a refused Stop", func(t *testing.T) {
		r := newRig(t, true)
		conn := r.connect()
		r.store.failWith(errBoom)

		r.sup.Stop()
		refused(t, r.expect(KindStop), KindStop)
		r.sup.Start()
		held(t, r.expect(KindStart), KindStart)
		r.phase(PhaseConnected)

		r.store.failWith(nil)
		r.advance(testRetry, KindStop, KindStart)
		r.status(connectingAfter(0))
		assert.True(t, conn.closedOnce(), "the Stop took effect before the Start")
		r.nextDial()
	})
}

func TestDialsThatNeverAnswerAreCancelled(t *testing.T) {
	r := newRig(t, false)
	r.sup.Start()
	r.expect(KindStart)

	// The cap is 4s, so the waits are 1, 2, 4, 4.
	for i, wait := range []time.Duration{1, 2, 4, 4, 0} {
		call := r.nextDial()
		require.NoError(t, call.ctx.Err(), "attempt %d is wanted while it is connecting", i+1)

		r.advance(connectT, KindTimeout)
		recv(t, call.ctx.Done(), "cancel of the dial")
		recv(t, call.returned, "return of the dial")
		if wait > 0 {
			r.status(waitingAfter(i + 1))
			r.advance(wait*time.Second, KindTimeout)
		}
	}

	r.status(Status{Phase: PhaseGaveUp, Failures: 5})
	assert.Zero(t, r.dialer.inflight.Load(), "no dial is left after giving up")
	r.pending()
}

func TestStopCancelsTheDialInFlight(t *testing.T) {
	r := newRig(t, false)
	r.sup.Start()
	r.expect(KindStart)
	call := r.nextDial()

	r.sup.Stop()
	r.expect(KindStop)
	recv(t, call.ctx.Done(), "cancel of the dial")
	recv(t, call.returned, "return of the dial")
}

func TestPingsThatOutliveTheirStateAreCancelled(t *testing.T) {
	t.Run("ping timeout", func(t *testing.T) {
		r := newRig(t, false)
		conn := r.connect()
		r.advance(heartbeatT, KindTimeout)
		ping := recv(t, conn.pings, "ping")
		require.NoError(t, ping.ctx.Err())

		r.advance(pingT, KindTimeout)
		recv(t, ping.ctx.Done(), "cancel of the ping")
		recv(t, ping.returned, "return of the ping")
		assert.Zero(t, conn.inflight.Load())
	})
	t.Run("stop", func(t *testing.T) {
		r := newRig(t, false)
		conn := r.connect()
		r.advance(heartbeatT, KindTimeout)
		ping := recv(t, conn.pings, "ping")

		r.sup.Stop()
		r.expect(KindStop)
		recv(t, ping.ctx.Done(), "cancel of the ping")
		recv(t, ping.returned, "return of the ping")
	})
}

// gateStore holds the first Save until the test lets it go, so a test can
// stop Run inside its start.
type gateStore struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newGateStore() *gateStore {
	return &gateStore{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *gateStore) Save(ctx context.Context, _ Status) error {
	g.once.Do(func() { close(g.entered) })
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestCloseWaitsForARunThatIsStarting(t *testing.T) {
	gate := newGateStore()
	sup := New(&Config{Dialer: newFakeDialer(), Clock: &fakeClock{}, Store: gate})
	ran := make(chan error, 1)
	go func() { ran <- sup.Run(t.Context()) }()
	recv(t, gate.entered, "Run inside its start")

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		sup.Close()
		select {
		case <-sup.finished:
		default:
			t.Error("Close returned before Run did")
		}
	}()
	close(gate.release)
	recv(t, closed, "return of Close")
	assert.NoError(t, recv(t, ran, "return of Run"))
}

func TestRunAfterCloseStartsNothing(t *testing.T) {
	store := &fakeStore{}
	dialer := newFakeDialer()
	clock := &fakeClock{}
	sup := New(&Config{Dialer: dialer, Clock: clock, Store: store})

	sup.Close()
	assert.NoError(t, sup.Run(t.Context()))
	assert.Empty(t, store.Saved(), "the machine never started")
	assert.Zero(t, dialer.inflight.Load())
	assert.Empty(t, clock.Pending())
	assert.ErrorIs(t, sup.Run(t.Context()), ErrRunTwice)

	// Nobody reads the mailbox, and Start must not wait for it.
	posted := make(chan struct{})
	go func() {
		defer close(posted)
		for range 2 * mailboxSize {
			sup.Start()
		}
	}()
	recv(t, posted, "return of Start")
}

func TestStopAllWaitsForRunningCallbacks(t *testing.T) {
	clock := &fakeClock{}
	tm := &timers{clock: clock, byKey: map[string]Timer{}}
	entered, release := make(chan struct{}), make(chan struct{})
	var finished, lateRan atomic.Bool
	tm.arm("running", time.Second, func() {
		close(entered)
		<-release
		finished.Store(true)
	})
	running := clock.Last()
	tm.arm("late", time.Second, func() { lateRan.Store(true) })
	late := clock.Last()
	// The callback is let go from inside stopAll, so that stopAll can only
	// see it finished by waiting for it.
	late.onStop = func() { close(release) }

	// Stop lost the race: the callback has begun when stopAll runs.
	go running.Deliver()
	recv(t, entered, "callback start")
	tm.stopAll()
	assert.True(t, finished.Load(), "stopAll returned before the callback did")

	late.Deliver()
	assert.False(t, lateRan.Load(), "a callback that begins after stopAll does nothing")
}

// kindless is an event the definition has no transition for.
type kindless struct{}

func (kindless) Kind() Kind { return 0 }

func TestRunEndsWhenTheDefinitionCantHandleAnEvent(t *testing.T) {
	r := newRig(t, false)
	r.sup.post(kindless{})
	err := recv(t, r.done, "end of Run")
	assert.ErrorIs(t, err, fsm.ErrUnhandled)
}
