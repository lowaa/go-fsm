package connsup

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lowaa/go-statechart"
	"github.com/lowaa/go-statechart/chartactor"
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

	r.start()
	r.expect(KindStart)
	r.status(connectingAfter(0))
	r.armed(TimerConnect)

	call := r.nextDial()
	assert.Equal(t, "example:1", call.addr)
	conn := newFakeConn()
	call.succeed(conn)
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected})
	r.armed(TimerHeartbeat)
	assert.Equal(t, []time.Duration{heartbeatT}, r.clock.Pending(), "leaving Connecting stopped its timer")

	for range 2 {
		r.advance(heartbeatT, KindTimeout)
		r.armed(TimerPingTimeout)
		recv(t, conn.pings, "ping").succeed()
		r.expect(KindPinged)
		r.armed(TimerHeartbeat)
		r.status(Status{Phase: PhaseConnected})
	}
	assert.False(t, conn.closed())
}

func TestDialFailureThenSuccess(t *testing.T) {
	r := newRig(t, false)
	r.start()
	r.expect(KindStart)

	r.nextDial().fail(errBoom)
	r.expect(KindDialFailed)
	r.status(waitingAfter(1))
	r.armed(TimerBackoff)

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
	r.start()
	r.expect(KindStart)

	// The cap is 4s, so the fourth wait stays at 4s instead of 8s.
	for i, wait := range []time.Duration{1, 2, 4, 4} {
		wait *= time.Second
		r.nextDial().fail(errBoom)
		r.expect(KindDialFailed)
		r.status(waitingAfter(i + 1))
		r.armed(TimerBackoff)
		// The backoff timer goes off at the wait, not before.
		r.advance(wait - time.Millisecond)
		r.armed(TimerBackoff)
		r.status(waitingAfter(i + 1))
		r.advance(time.Millisecond, KindTimeout)
		r.status(connectingAfter(i + 1))
	}

	r.nextDial().fail(errBoom)
	r.expect(KindDialFailed)
	r.status(Status{Phase: PhaseGaveUp, Failures: 5})
	r.armed()

	// Start is the way out of GaveUp, with a clean count.
	r.start()
	r.expect(KindStart)
	r.status(connectingAfter(0))
	r.armed(TimerConnect)
}

func TestConnectTimeoutMakesLateDialStale(t *testing.T) {
	r := newRig(t, false)
	r.dialer.stubborn.Store(true) // the answer arrives after the cancel
	r.start()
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
	r.closed(late) // the stale connection
	r.armed(TimerConnect)

	live := newFakeConn()
	second.succeed(live)
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected})
	r.armed(TimerHeartbeat)
	assert.False(t, live.closed())
	assert.True(t, late.closedOnce())
}

func TestLateDialWhileWaitingIsClosed(t *testing.T) {
	r := newRig(t, false)
	r.dialer.stubborn.Store(true) // the answer arrives after the cancel
	r.start()
	r.expect(KindStart)
	call := r.nextDial()
	r.advance(connectT, KindTimeout)

	late := newFakeConn()
	call.succeed(late)
	r.expect(KindDialled)
	r.status(waitingAfter(1))
	r.closed(late)
	r.armed(TimerBackoff)
}

func TestPingFailureRetries(t *testing.T) {
	r := newRig(t, false)
	conn := r.connect()
	r.advance(heartbeatT, KindTimeout)

	recv(t, conn.pings, "ping").fail(errBoom)
	r.expect(KindPingFailed)
	r.status(waitingAfter(1))
	r.closed(conn)
	r.armed(TimerBackoff)

	r.advance(time.Second, KindTimeout)
	next := newFakeConn()
	r.nextDial().succeed(next)
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected}) // the failure count starts over
}

// The connection is closed only once the ping on it has returned: the ping
// is cancelled when Pinging is left, but this one ignores its cancel for a
// while.
func TestPingTimeoutRetriesAndLatePingIsIgnored(t *testing.T) {
	r := newRig(t, false)
	conn := r.connect()
	conn.stubborn.Store(true) // the late answer arrives after the cancel
	t.Cleanup(conn.releaseAll)
	r.advance(heartbeatT, KindTimeout)
	slow := recv(t, conn.pings, "ping")

	r.advance(pingT, KindTimeout)
	r.status(waitingAfter(1))
	r.armed(TimerBackoff)
	recv(t, slow.ctx.Done(), "cancel of the ping")
	none(t, conn.closing, "close while the ping is still running")

	slow.succeed()
	r.expect(KindPinged)
	r.closed(conn)
	r.status(waitingAfter(1))
	r.armed(TimerBackoff)
}

func TestStopFromEveryState(t *testing.T) {
	tests := []struct {
		name string
		to   func(r *rig) (late func())
	}{
		{"connecting", func(r *rig) func() {
			r.start()
			r.expect(KindStart)
			call := r.nextDial()
			return func() {
				c := newFakeConn()
				call.succeed(c)
				r.expect(KindDialled)
				r.closed(c) // a connection that arrives after Stop
			}
		}},
		{"waiting", func(r *rig) func() {
			r.start()
			r.expect(KindStart)
			r.nextDial().fail(errBoom)
			r.expect(KindDialFailed)
			return nil
		}},
		{"healthy", func(r *rig) func() {
			conn := r.connect()
			return func() { r.closed(conn) }
		}},
		{"pinging", func(r *rig) func() {
			conn := r.connect()
			r.advance(heartbeatT, KindTimeout)
			recv(t, conn.pings, "ping")
			return func() { r.closed(conn) }
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, false)
			r.dialer.stubborn.Store(true) // a connection can still arrive after Stop
			after := tc.to(r)

			r.stop()
			r.expect(KindStop)
			r.phase(PhaseStopped)
			r.armed()
			if after != nil {
				after()
			}
			r.armed()
		})
	}
}

func TestStopWhenStoppedIsIgnored(t *testing.T) {
	r := newRig(t, false)
	r.stop()
	r.expect(KindStop)
	r.status(Status{Phase: PhaseStopped})
}

// A Timeout whose Gen is out of date, as a timer that went off just as it
// was stopped delivers, is ignored. Attempt 1's connect timeout, posted
// again, makes one.
func TestStaleTimeoutIsIgnored(t *testing.T) {
	r := newRig(t, false)
	r.start()
	r.expect(KindStart)
	var attempt1 int
	r.inspect(func(c *Context) { attempt1, _ = c.Timers.Gen(TimerConnect) })
	first := r.nextDial()

	r.advance(connectT, KindTimeout)
	r.advance(time.Second, KindTimeout)
	second := r.nextDial()
	r.status(connectingAfter(1))
	r.armed(TimerConnect)

	// Attempt 1's timer, stopped, can't fire now; but one that went off just
	// as it was stopped is already in the mailbox, as this one is.
	r.post(Timeout{Timer: TimerConnect, Gen: attempt1})
	r.expectIgnored(KindTimeout)
	r.status(connectingAfter(1))
	r.armed(TimerConnect)

	// The same goes for a timer that has nothing to do in this state.
	r.post(Timeout{Timer: TimerHeartbeat, Gen: 1})
	r.expectIgnored(KindTimeout)
	r.status(connectingAfter(1))

	// The timeout cancelled attempt 1, whose end the runner doesn't report.
	recv(t, first.returned, "end of the cancelled dial")
	r.post(DialFailed{Attempt: 1, Err: errBoom})
	r.expect(KindDialFailed)
	r.status(connectingAfter(1)) // attempt 1's failure is stale too
	second.succeed(newFakeConn())
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected})
}

func TestStoreFailureIsRetriedOnceItRecovers(t *testing.T) {
	r := newRig(t, true)
	r.start()
	// The actor's own start saves Stopped before the Start event arrives, but
	// machine.Start isn't reported as a step: the first is Start's.
	r.expect(KindStart)
	assert.Equal(t, []Status{{Phase: PhaseStopped}, connectingAfter(0)}, r.store.Saved())

	r.store.failWith(errBoom)
	conn := newFakeConn()
	r.nextDial().succeed(conn)
	step := r.expect(KindDialled)
	require.ErrorIs(t, step.Err, statechart.ErrCommit)
	assert.ErrorIs(t, step.Err, errBoom)
	r.status(connectingAfter(0)) // the move was refused
	r.retrying()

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
	r.start()
	r.expect(KindStart)
	r.nextDial()

	r.sup.Close()
	r.shutDown(nil)
}

// closingStore holds a save of the Stopped status, once armed, until the
// actor's context is cancelled: so the Stop that leaves Connected is still in
// hand when Close begins.
type closingStore struct {
	armed   atomic.Bool
	entered chan struct{}
}

func (s *closingStore) Save(ctx context.Context, st Status) error {
	if st.Phase == PhaseStopped && s.armed.Load() {
		close(s.entered)
		<-ctx.Done()
	}
	return nil
}

// Close can come while the actor is handling an event that leaves Connected.
// The event finishes, but no cleanup starts after Close, so the connection
// must still be closed by Run on its way out.
func TestCloseWhileLeavingConnectedClosesTheConnection(t *testing.T) {
	store := &closingStore{entered: make(chan struct{})}
	r := newRigWith(t, func(c *Config) { c.Store = store })
	conn := r.connect()

	store.armed.Store(true)
	r.stop()
	recv(t, store.entered, "the Stop's save")
	closed := make(chan struct{})
	go func() { r.sup.Close(); close(closed) }()
	r.closed(conn)
	recv(t, closed, "Close")
	r.shutDown(nil)
}

func TestRunTwice(t *testing.T) {
	r := newRig(t, false)
	r.start()
	r.expect(KindStart)
	assert.ErrorIs(t, r.sup.Run(t.Context()), ErrRunTwice)
}

func TestNewNeedsADialer(t *testing.T) {
	assert.Panics(t, func() { New(&Config{}) })
}

func TestStartFailsWhenTheStoreIsDown(t *testing.T) {
	st := newFakeStore()
	st.failWith(errBoom)
	sup := New(&Config{Dialer: newFakeDialer(), Clock: &fakeClock{}, Store: st})
	assert.ErrorIs(t, sup.Run(t.Context()), statechart.ErrCommit)
}

// The user's last request must be the machine's last event. A refused Start
// followed by a Stop must not end with the supervisor running, nor a refused
// Stop followed by a Start with it stopped.
func TestRefusedCommitKeepsEventsInOrder(t *testing.T) {
	refused := func(t *testing.T, s Step, kind Kind) {
		t.Helper()
		require.Equal(t, kind, s.Event.Kind())
		require.ErrorIs(t, s.Err, statechart.ErrCommit)
	}
	// An event held behind a refused one isn't handled, so it reports no
	// step until the retry: the order of the steps then is the order the
	// machine saw them in.

	t.Run("a Stop behind a refused Start", func(t *testing.T) {
		r := newRig(t, true)
		r.stop() // the actor is up, and has saved Stopped
		r.expect(KindStop)
		r.store.failWith(errBoom)

		r.start()
		refused(t, r.expect(KindStart), KindStart)
		r.stop() // held behind the Start
		r.phase(PhaseStopped)
		r.retrying()

		// The Store is still down at the retry: the Stop stays behind.
		r.advance(testRetry)
		refused(t, r.expect(KindStart), KindStart)
		r.retrying()

		r.store.failWith(nil)
		r.advance(testRetry, KindStart, KindStop)
		r.phase(PhaseStopped)
		r.armed()
		assert.Equal(t, []Status{{Phase: PhaseStopped}, connectingAfter(0), {Phase: PhaseStopped}}, r.store.Saved())
	})

	t.Run("a Start behind a refused Stop", func(t *testing.T) {
		r := newRig(t, true)
		conn := r.connect()
		r.store.failWith(errBoom)

		r.stop()
		refused(t, r.expect(KindStop), KindStop)
		r.start() // held behind the Stop
		r.phase(PhaseConnected)

		r.store.failWith(nil)
		r.advance(testRetry, KindStop, KindStart)
		r.status(connectingAfter(0))
		r.closed(conn) // the Stop took effect before the Start
		r.nextDial()
	})
}

func TestDialsThatNeverAnswerAreCancelled(t *testing.T) {
	r := newRig(t, false)
	r.start()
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
	r.armed()
}

func TestStopCancelsTheDialInFlight(t *testing.T) {
	r := newRig(t, false)
	r.start()
	r.expect(KindStart)
	call := r.nextDial()

	r.stop()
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

		r.stop()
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
	store := newFakeStore()
	dialer := newFakeDialer()
	clock := &fakeClock{}
	sup := New(&Config{Dialer: dialer, Clock: clock, Store: store})

	sup.Close()
	assert.NoError(t, sup.Run(t.Context()))
	assert.Empty(t, store.Saved(), "the machine never started")
	assert.Zero(t, dialer.inflight.Load())
	assert.Empty(t, clock.Pending())
	assert.ErrorIs(t, sup.Run(t.Context()), ErrRunTwice)

	// Nobody reads the mailbox: Start says so rather than wait for it.
	assert.ErrorIs(t, sup.Start(), chartactor.ErrClosed)
	assert.ErrorIs(t, sup.Stop(), chartactor.ErrClosed)

	// Close again, as an owner's deferred Close would: Run has finished.
	closed := make(chan struct{})
	go func() { sup.Close(); close(closed) }()
	recv(t, closed, "a second Close")
}

// kindless is an event the definition has no transition for.
type kindless struct{}

func (kindless) Kind() Kind { return 0 }

func TestRunEndsWhenTheDefinitionCantHandleAnEvent(t *testing.T) {
	r := newRig(t, false)
	r.post(kindless{})
	err := recv(t, r.done, "end of Run")
	assert.ErrorIs(t, err, statechart.ErrUnhandled)
}
