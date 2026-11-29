package connsup

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

// A rewrite a commit has superseded is stopped, and stale if it goes off
// anyway, as a Stop can lose the race: a status that goes dirty again gets a rewrite of its own, a full
// CommitRetry after it went dirty.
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
	rewrite := r.clock.Last()
	r.clock.Advance(testRetry / 2)
	rewrite.Stop() // the clock begins the call, so the saver's Stop will lose the race

	r.store.failWith(nil)
	r.start()
	r.expect(KindStart)
	r.tried(connectingAfter(0)) // saved, so the armed rewrite is stale
	r.store.failWith(errBoom)
	r.nextDial().succeed(newFakeConn())
	r.expect(KindDialled)
	r.tried(Status{Phase: PhaseConnected}) // dirty again, with a rewrite of its own

	rewrite.Deliver() // the stopped rewrite goes off anyway: its Stop lost the race
	r.clock.Advance(testRetry / 2)
	r.inspect(func(*Context) {})
	none(t, r.store.tries, "the stale rewrite")
	r.clock.Advance(testRetry / 2)
	r.tried(Status{Phase: PhaseConnected})
}
