package connsup

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

// tried reads the Store's next save, failed or not.
func (r *rig) tried(want Status) {
	r.t.Helper()
	assert.Equal(r.t, want, recv(r.t, r.store.tries, "save"))
}

// Under SaveLater a failed save doesn't stop the supervisor: the move goes
// ahead, and the status is rewritten after a backoff that doubles while the
// Store stays down.
func TestSaveLaterCarriesOnAndRewrites(t *testing.T) {
	r := newRigSaving(t, true, SaveLater)
	r.start()
	r.expect(KindStart)
	r.tried(Status{Phase: PhaseStopped})
	r.tried(connectingAfter(0))

	r.store.failWith(errBoom)
	r.nextDial().succeed(newFakeConn())
	require.NoError(t, r.expect(KindDialled).Err, "the move isn't refused")
	r.status(Status{Phase: PhaseConnected})
	r.tried(Status{Phase: PhaseConnected})
	assert.Contains(t, r.clock.Pending(), testRetry, "the rewrite's wait")

	// The Store is still down: the rewrite fails, and waits twice as long.
	r.clock.Advance(testRetry)
	r.tried(Status{Phase: PhaseConnected})
	r.inspect(func(*Context) {}) // the rewrite has re-armed itself
	assert.Contains(t, r.clock.Pending(), 2*testRetry)

	r.store.failWith(nil)
	r.clock.Advance(2 * testRetry)
	r.tried(Status{Phase: PhaseConnected})
	r.inspect(func(*Context) {})
	assert.Equal(t, []Status{{Phase: PhaseStopped}, connectingAfter(0), {Phase: PhaseConnected}}, r.store.Saved())
	assert.NotContains(t, r.clock.Pending(), 4*testRetry, "nothing left to rewrite")
}

// A commit that saves after the Store recovers leaves the rewrite nothing to
// do: the live status is saved.
func TestSaveLaterCommitSupersedesTheRewrite(t *testing.T) {
	r := newRigSaving(t, true, SaveLater)
	conn := r.connect()
	r.tried(Status{Phase: PhaseStopped})
	r.tried(connectingAfter(0))
	r.tried(Status{Phase: PhaseConnected})
	r.store.failWith(errBoom)
	r.advance(heartbeatT, KindTimeout)
	recv(t, conn.pings, "ping").fail(errBoom)
	r.expect(KindPingFailed)
	r.status(waitingAfter(1))

	r.tried(waitingAfter(1)) // the failed save that made it dirty

	r.store.failWith(nil)
	r.stop()
	r.expect(KindStop)
	stopped := Status{Phase: PhaseStopped, Failures: 1}
	r.tried(stopped)
	assert.NotContains(t, r.clock.Pending(), testRetry, "the commit stopped the rewrite")
	r.clock.Advance(testRetry)
	r.inspect(func(*Context) {})
	none(t, r.store.tries, "rewrite of a status a commit has saved")
	saved := r.store.Saved()
	assert.Equal(t, stopped, saved[len(saved)-1])
}

// A rewrite a commit has superseded is stopped; one whose call was already
// queued when the commit stopped it finds itself stale, and saves nothing. A
// status that goes dirty again gets a rewrite of its own, a full CommitRetry
// after it went dirty.
func TestSaveLaterSupersededRewriteIsStale(t *testing.T) {
	r := newRigSaving(t, true, SaveLater)
	r.connect()
	r.tried(Status{Phase: PhaseStopped})
	r.tried(connectingAfter(0))
	r.tried(Status{Phase: PhaseConnected})

	r.store.failWith(errBoom)
	r.stop()
	r.expect(KindStop)
	r.tried(Status{Phase: PhaseStopped}) // dirty; its rewrite is due at testRetry

	// Hold the actor, so the Start and then the rewrite's call queue behind.
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo) // a failed check mustn't leave the actor held, or Close hangs
	go func() {
		_ = r.sup.actor.Inspect(context.Background(), func(statechart.View[State], *Context) {
			close(held)
			<-release
		})
	}()
	<-held
	r.store.failWith(nil)
	r.start()
	r.clock.Advance(testRetry) // the rewrite's call is queued, behind the Start
	letGo()
	r.expect(KindStart)
	r.tried(connectingAfter(0)) // saved: its Stop of the queued rewrite comes too late
	r.inspect(func(*Context) {})
	none(t, r.store.tries, "the stale rewrite")

	r.store.failWith(errBoom)
	r.nextDial().succeed(newFakeConn())
	r.expect(KindDialled)
	r.tried(Status{Phase: PhaseConnected}) // dirty again, with a rewrite of its own
	r.clock.Advance(testRetry / 2)
	r.inspect(func(*Context) {})
	none(t, r.store.tries, "a rewrite before CommitRetry")
	r.clock.Advance(testRetry / 2)
	r.tried(Status{Phase: PhaseConnected})
}
