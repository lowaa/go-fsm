package rollout

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart/chartactor"
)

var (
	bakeT   = testPolicy.Bake
	sampleT = testPolicy.SampleEvery
)

func ungated(c *Config) { c.Plan = Plan{Steps: testPlan.Steps} }

func TestGoodRollout(t *testing.T) {
	r := newRig(t, ungated)
	r.status(Status{Phase: PhaseIdle})
	r.toBaking()
	assert.Equal(t, []time.Duration{sampleT, bakeT}, r.clock.Pending())

	for step := 2; step <= 3; step++ {
		r.bake(good)
		r.phase(PhaseShifting)
		r.shifted(step)
	}
	r.bake(good)
	r.status(Status{Phase: PhaseDone, Step: 3, Weight: 100})
	assert.Empty(t, r.clock.Pending(), "done: no timer left")

	rows := r.audit.Rows()
	assert.Equal(t, "start", rows[0].Event)
	last := rows[len(rows)-1]
	assert.Equal(t, []State{Done}, last.Snapshot.Leaves)
	assert.Equal(t, []string{"baked: rolled out at 100%"}, last.Traffic)
	assert.Equal(t, []string{"Baking --Timeout--> Advance [last step] -> Done"}, last.Taken)
	r.shutDown()
}

func TestBadRolloutRollsBack(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()

	assert.Equal(t, TimerSample, r.next().Timer)
	r.sampled(bad, nil)
	r.status(Status{Phase: PhaseBaking, Step: 1, Weight: 25, Health: Degraded})
	assert.Equal(t, TimerSample, r.next().Timer)
	r.sampled(bad, nil) // the second in a row: breached, which raises Abort
	r.status(Status{Phase: PhaseRollingBack, Step: 1, Weight: 25})
	assert.Empty(t, r.clock.Pending(), "leaving Rollout stopped every timer")
	r.rolledBack()

	rows := r.audit.Rows()
	require.GreaterOrEqual(t, len(rows), 3)
	breach, abort, rolledBack := rows[len(rows)-3], rows[len(rows)-2], rows[len(rows)-1]
	assert.Equal(t, []State{Baking, Breached, Pending}, breach.Snapshot.Leaves)
	assert.Equal(t, []string{"error rate 5.00% (limit 1.00%): 2 bad in a row"}, breach.Health)
	assert.Equal(t, "Abort", abort.Event)
	assert.Equal(t, []string{"rolling back: health breached"}, abort.Notes)
	assert.Equal(t, []string{"rolled back"}, rolledBack.Notes)
	r.shutDown()
}

func TestPauseAndResumeMidBake(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	r.next()
	r.sampled(bad, nil)
	r.advance(time.Minute) // part way through the bake

	require.NoError(t, r.ctl.Pause())
	r.expect(KindPause)
	r.status(Status{Phase: PhasePaused, Step: 1, Weight: 25})
	assert.Empty(t, r.clock.Pending(), "pausing stopped the timers")
	r.advance(time.Hour)

	require.NoError(t, r.ctl.Resume())
	r.expect(KindResume)
	r.status(Status{Phase: PhaseBaking, Step: 1, Weight: 25, Health: Degraded})
	assert.Equal(t, []time.Duration{sampleT, bakeT}, r.clock.Pending(), "the bake starts over")
	r.shutDown()
}

func TestPauseCancelsTheShift(t *testing.T) {
	r := newRig(t, nil)
	require.NoError(t, r.ctl.Start())
	r.expect(KindStart)
	r.call(opCreate, 0).ok()
	r.expect(KindCanaryReady)
	shift := r.call(opWeight, 25)

	require.NoError(t, r.ctl.Pause())
	r.expect(KindPause)
	recv(t, shift.ctx.Done(), "cancel of the shift")
	recv(t, shift.returned, "return of the shift")

	require.NoError(t, r.ctl.Resume())
	r.expect(KindResume)
	r.phase(PhaseShifting)
	r.shifted(1) // shifted again, from the start
}

func TestGatedStepPromotedByPromote(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	r.bake(good)
	r.shifted(2)

	// Step 2 is gated: its bake ends, and starts over.
	r.bake(good)
	r.status(Status{Phase: PhaseBaking, Step: 2, Weight: 50, Health: Healthy})
	assert.Contains(t, r.clock.Pending(), bakeT)
	_, err := r.ctl.Promote(t.Context())
	require.ErrorIs(t, err, ErrNotPromoted)
	assert.ErrorContains(t, err, "awaits approval")
	r.expect(KindPromote)

	require.ErrorIs(t, r.ctl.Approve(t.Context(), r.ctl.NewApproval(3, "alice")), ErrNotCurrent)
	r.expect(KindApprove)
	require.NoError(t, r.ctl.Approve(t.Context(), r.ctl.NewApproval(2, "alice")))
	r.expect(KindApprove)
	r.status(Status{Phase: PhaseBaking, Step: 2, Weight: 50, Health: Healthy, Approved: true})
	assert.Equal(t, []string{"step 2 approved by alice"}, r.audit.last().Notes)

	promoted := make(chan int, 1)
	go func() {
		w, err := r.ctl.Promote(context.Background())
		assert.NoError(t, err)
		promoted <- w
	}()
	r.expect(KindPromote)
	shift := r.call(opWeight, 100)
	r.status(Status{Phase: PhaseShifting, Step: 3, Weight: 50, Health: Healthy})
	none(t, promoted, "Promote's return before the weight is set")
	shift.ok()
	r.expect(KindWeightSet)
	assert.Equal(t, 100, recv(t, promoted, "Promote's return"))
	r.status(Status{Phase: PhaseBaking, Step: 3, Weight: 100, Health: Healthy})

	// Promote ends the last bake too, with no weight to wait for.
	w, err := r.ctl.Promote(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 100, w)
	r.expect(KindPromote)
	r.phase(PhaseDone)
}

// An approval is stored before it's sent, so its caller giving up doesn't
// withdraw it: a call whose ctx is already done still runs.
func TestApproveIsDurable(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Held, the actor can't answer before Approve gives up: an answer
	// already there would be returned instead of ErrAbandoned.
	letGo := r.hold()
	assert.ErrorIs(t, r.ctl.Approve(ctx, r.ctl.NewApproval(1, "alice")), chartactor.ErrAbandoned)
	letGo()
	r.expect(KindApprove)
	r.status(Status{Phase: PhaseBaking, Step: 1, Weight: 25, Health: Healthy, Approved: true})
}

func TestAuditOutageIsRetriedWithBackoff(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	r.audit.down()

	r.clock.Advance(sampleT)
	r.expectRefused(KindTimeout)
	require.NoError(t, r.ctl.Pause()) // held behind the refused Timeout
	r.phase(PhaseBaking)
	// The waits double from After, up to Max.
	for _, wait := range []time.Duration{testRetryAfter, 2 * testRetryAfter, 2 * time.Second, 2 * time.Second} {
		assert.Contains(t, r.clock.Pending(), wait)
		r.advance(wait)
		r.expectRefused(KindTimeout)
	}

	r.audit.up()
	r.advance(2*time.Second, KindTimeout, KindPause)
	r.status(Status{Phase: PhasePaused, Step: 1, Weight: 25})
	rows := r.audit.Rows()
	assert.Equal(t, []string{"Timeout", "Pause"}, events(rows[len(rows)-2:]), "in the order they came")
	assert.NotContains(t, r.clock.Pending(), testRetryAfter, "no retry left")
}

// Processed is for tests: without it, the controller runs the same.
func TestRunsWithoutProcessed(t *testing.T) {
	ctl, err := New(&Config{Plan: testPlan, Cluster: newFakeCluster(), Metrics: newFakeMetrics(), Audit: newFakeAudit(), Clock: &fakeClock{}})
	require.NoError(t, err)
	go func() { _ = ctl.Run(t.Context()) }()
	t.Cleanup(func() { _ = ctl.Close(context.Background()) })
	require.NoError(t, ctl.Start())
	// Inspect queues behind the Start, so the status is the Start's.
	require.NoError(t, ctl.actor.Inspect(t.Context(), func(chartView, *Context) {}))
	assert.Equal(t, PhasePreparing, ctl.Status().Phase)
}

func TestStartFailsWhenTheAuditStoreIsDown(t *testing.T) {
	audit := newFakeAudit()
	audit.down()
	ctl, err := New(&Config{Plan: testPlan, Cluster: newFakeCluster(), Metrics: newFakeMetrics(), Audit: audit, Clock: &fakeClock{}})
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- ctl.Run(t.Context()) }()
	assert.ErrorContains(t, recv(t, done, "end of Run"), "commit failed")
}

func TestRestartFromTheAuditLog(t *testing.T) {
	first := newRig(t, nil)
	first.toBaking()
	first.next()
	first.sampled(bad, nil)
	first.shutDown()

	r := newRig(t, func(c *Config) { c.From = roundTrip(t, first.audit.last()) })
	r.expect(KindRecover)
	r.status(Status{Phase: PhaseBaking, Step: 1, Weight: 25, Health: Degraded})
	assert.Equal(t, []time.Duration{sampleT, bakeT}, r.clock.Pending(), "the restored timers start over")
	// The step bakes on from where it was: degraded, it waits; then it recovers.
	r.next()
	r.sampled(good, nil)
	r.bake(good)
	r.shifted(2)
}

// Step 1 is approved, and the bake promotes to gated step 2. That row is
// saved, but the store refuses the row of Approval's reset, raised after it,
// and the controller stops before the retry. The restart finds Approved at
// step 2, which nobody approved: step 2 must still wait.
func TestRestartWithAStaleApprovalWaits(t *testing.T) {
	first := newRig(t, nil)
	first.toBaking()
	require.NoError(t, first.ctl.Approve(t.Context(), first.ctl.NewApproval(1, "alice")))
	first.expect(KindApprove)
	first.audit.refuseIf(func(row *Row) bool { return row.Event == "StepStarted" })
	for first.next().Timer != TimerBake {
		first.sampled(good, nil)
	}
	first.shutDown()
	last := first.audit.last()
	require.Equal(t, []State{Shifting, Healthy, Approved}, last.Snapshot.Leaves)

	r := newRig(t, func(c *Config) { c.From = roundTrip(t, last) })
	r.expect(KindRecover)
	r.shifted(2)
	r.bake(good)
	r.status(Status{Phase: PhaseBaking, Step: 2, Weight: 50, Health: Healthy})
	assert.Equal(t, []string{"step 2 waits: the step awaits approval"}, r.audit.last().Traffic)
}

// The approvals the caller stored are replayed after a restart, as Approve's
// durability relies on.
func TestRestartReplaysTheStoredApprovals(t *testing.T) {
	first := newRig(t, nil)
	first.toBaking()
	first.bake(good)
	first.shifted(2)
	first.shutDown()

	r := newRig(t, func(c *Config) {
		c.From = roundTrip(t, first.audit.last())
		c.Approvals = []StoredApproval{{Step: 1, At: 1, By: "bob"}, {Step: 2, At: 2, By: "alice"}}
	})
	r.expect(KindRecover)
	r.expect(KindApprove) // step 1's, passed: refused
	r.expect(KindApprove)
	r.status(Status{Phase: PhaseBaking, Step: 2, Weight: 50, Health: Healthy, Approved: true})
	assert.Equal(t, []string{"step 2 approved by alice"}, r.audit.last().Notes)
}

// Bob approves step 2 at step 1: too early, so it's refused, but he stored
// it first, as the contract says. The rollout reaches step 2, and a restart
// replays what he stored: it is still refused, as it was made at step 1.
func TestARefusedApprovalStaysRefusedOnReplay(t *testing.T) {
	first := newRig(t, nil)
	first.toBaking()
	early := first.ctl.NewApproval(2, "bob")
	require.ErrorIs(t, first.ctl.Approve(t.Context(), early), ErrNotCurrent)
	first.expect(KindApprove)
	first.bake(good)
	first.shifted(2)
	first.shutDown()

	r := newRig(t, func(c *Config) {
		c.From = roundTrip(t, first.audit.last())
		c.Approvals = []StoredApproval{early}
	})
	r.expect(KindRecover)
	r.expect(KindApprove)
	r.status(Status{Phase: PhaseBaking, Step: 2, Weight: 50, Health: Healthy})
	r.bake(good)
	assert.Equal(t, []string{"step 2 waits: the step awaits approval"}, r.audit.last().Traffic)
}

// A rollback the controller stopped in the middle of carries on after a
// restart.
func TestRestartMidRollbackRollsBack(t *testing.T) {
	first := newRig(t, nil)
	first.toBaking()
	require.NoError(t, first.ctl.Abort("by hand"))
	first.expect(KindAbort)
	stuck := first.call(opWeight, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, first.ctl.Close(ctx), chartactor.ErrCloseTimeout)
	recv(t, stuck.returned, "return of the rollback's call")
	require.Equal(t, []State{RollingBack}, first.audit.last().Snapshot.Leaves)

	r := newRig(t, func(c *Config) { c.From = roundTrip(t, first.audit.last()) })
	r.expect(KindRecover)
	r.phase(PhaseRollingBack)
	r.rolledBack()
}

// A shift cancelled by a pause can still succeed after the resume, while the
// resumed shift is in flight: its answer is stale, so it doesn't end the
// shift. (A cancelled shift's failure isn't posted at all; one that failed
// just before the pause can be, after the resume, and the machine test has
// its attempt guard.)
func TestPauseMidShiftMakesTheCancelledShiftStale(t *testing.T) {
	r := newRig(t, nil)
	r.cluster.stubborn.Store(true)
	require.NoError(t, r.ctl.Start())
	r.expect(KindStart)
	r.call(opCreate, 0).ok()
	r.expect(KindCanaryReady)
	cancelled := r.call(opWeight, 25)
	require.NoError(t, r.ctl.Pause())
	r.expect(KindPause)
	require.NoError(t, r.ctl.Resume())
	r.expect(KindResume)
	resumed := r.call(opWeight, 25)

	cancelled.ok()
	r.expectIgnored(KindWeightSet)
	r.phase(PhaseShifting)
	resumed.ok()
	r.expect(KindWeightSet)
	r.phase(PhaseBaking)
}

func TestRestartWhileShiftingShiftsAgain(t *testing.T) {
	first := newRig(t, nil)
	require.NoError(t, first.ctl.Start())
	first.expect(KindStart)
	first.call(opCreate, 0).ok()
	first.expect(KindCanaryReady)
	first.call(opWeight, 25) // never answered
	first.shutDown()

	r := newRig(t, func(c *Config) { c.From = roundTrip(t, first.audit.last()) })
	r.expect(KindRecover)
	r.shifted(1)
}

// A breach's row is saved, but the store refuses the Abort's, and the
// controller stops before the retry. The restart finds the machine in
// Breached, and rolls back.
func TestRestartInBreachedRollsBack(t *testing.T) {
	first := newRig(t, nil)
	first.toBaking()
	first.audit.refuseIf(func(row *Row) bool { return row.Event == "Abort" })
	first.next()
	first.sampled(bad, nil)
	first.next()
	recv(t, first.metrics.calls, "metrics call").reply <- metricsReply{rate: bad}
	first.expectRefused(KindSampled) // its first microstep, to Breached, is saved
	first.shutDown()
	assert.Equal(t, []State{Baking, Breached, Pending}, first.audit.last().Snapshot.Leaves)

	r := newRig(t, func(c *Config) { c.From = roundTrip(t, first.audit.last()) })
	r.expect(KindRecover)
	r.phase(PhaseRollingBack)
	r.rolledBack()
}

// A row an older version saved, before the Approval region existed, is
// completed: its rollout goes on with step 1 not approved.
func TestRestartFromAnOlderRow(t *testing.T) {
	c := NewContext(&testPlan, &testPolicy)
	c.Step, c.Weight = 1, 25
	old := &Row{Version: 1, Snapshot: &Snapshot{Leaves: []State{Baking, Healthy}}, Context: c}

	r := newRig(t, func(cfg *Config) { cfg.From = roundTrip(t, old) })
	r.expect(KindRecover)
	r.status(Status{Phase: PhaseBaking, Step: 1, Weight: 25, Health: Healthy})
	assert.Equal(t, []State{Baking, Healthy, Pending}, r.audit.last().Snapshot.Leaves)
}

// The rollback waits for the shift it cancelled: a shift still finishing
// could set its weight after the rollback's. The test runs in a synctest
// bubble, so synctest.Wait returns only once every goroutine is blocked: a
// rollback that didn't wait would have made its call by then, while the
// shift is still held.
func TestRollbackWaitsForTheCancelledShift(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, nil)
		r.cluster.stubborn.Store(true) // the shift's answer comes after its cancel
		require.NoError(t, r.ctl.Start())
		r.expect(KindStart)
		r.call(opCreate, 0).ok()
		r.expect(KindCanaryReady)
		shift := r.call(opWeight, 25)

		require.NoError(t, r.ctl.Abort("by hand"))
		r.expect(KindAbort)
		r.phase(PhaseRollingBack)
		synctest.Wait()
		assert.Equal(t, []string{"create 0", "create 0 returned", "weight 25"}, r.cluster.callLog(),
			"no rollback call while the shift is in flight")

		shift.ok()
		r.expectIgnored(KindWeightSet) // stale: the machine has left Shifting
		r.rolledBack()
		assert.Empty(t, r.cluster.overlapping())
	})
}

// Likewise for the create: a canary still being made when the rollout is
// aborted could otherwise come up after it was deleted.
func TestRollbackWaitsForTheCancelledCreate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, nil)
		r.cluster.stubborn.Store(true)
		require.NoError(t, r.ctl.Start())
		r.expect(KindStart)
		create := r.call(opCreate, 0)

		require.NoError(t, r.ctl.Abort("by hand"))
		r.expect(KindAbort)
		synctest.Wait()
		assert.Equal(t, []string{"create 0"}, r.cluster.callLog(), "no rollback call while the create is in flight")

		create.ok()
		r.expectIgnored(KindCanaryReady)
		r.deleted()
		assert.Empty(t, r.cluster.overlapping())
	})
}

func TestAbortWhilePausedRollsBack(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	require.NoError(t, r.ctl.Pause())
	r.expect(KindPause)
	require.NoError(t, r.ctl.Abort("by hand"))
	r.expect(KindAbort)
	r.rolledBack()
}

func TestAFailedRollbackKeepsTheCanary(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	require.NoError(t, r.ctl.Abort("by hand"))
	r.expect(KindAbort)
	r.call(opWeight, 0).fail(errBoom)
	r.expect(KindRolledBack)
	r.status(Status{Phase: PhaseFailed, Step: 1, Weight: 25})
	none(t, r.cluster.calls, "a delete")
}

func TestShiftFailureRollsBack(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	r.bake(good)
	r.call(opWeight, 50).fail(errBoom)
	r.expect(KindShiftFailed)
	assert.Equal(t, []string{"rolling back: shift failed: boom"}, r.audit.last().Notes)
	r.rolledBack()
}

// A create that failed may have left part of a canary, so it rolls back,
// which deletes it.
func TestAFailedCreateRollsBackTheCanary(t *testing.T) {
	r := newRig(t, nil)
	r.cluster.failReset.Store(true) // a reset against a part-made canary would fail
	require.NoError(t, r.ctl.Start())
	r.expect(KindStart)
	r.call(opCreate, 0).fail(errBoom)
	r.expect(KindCanaryFailed)
	r.phase(PhaseRollingBack)
	assert.Equal(t, []string{"rolling back: canary failed: boom"}, r.audit.last().Notes)
	r.deleted()
	assert.Equal(t, []string{"create 0", "create 0 returned", "delete 0", "delete 0 returned"}, r.cluster.callLog(),
		"no traffic was shifted, so no reset to fail before the delete")
	r.shutDown()
}

func TestNoSampleIsABadSample(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	r.next()
	r.sampled(0, errBoom)
	r.phase(PhaseBaking)
	r.status(Status{Phase: PhaseBaking, Step: 1, Weight: 25, Health: Degraded})
	assert.Equal(t, []string{"no sample: boom: 1 bad in a row"}, r.audit.last().Health)
}

func TestALateSampleIsBad(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	r.next()
	slow := recv(t, r.metrics.calls, "metrics call")
	r.next() // the next is due, and the first hasn't come
	r.status(Status{Phase: PhaseBaking, Step: 1, Weight: 25, Health: Degraded})
	assert.Equal(t, []string{"no sample: rollout: no sample within the sampling period: 1 bad in a row"}, r.audit.last().Health)
	slow.reply <- metricsReply{rate: good}
	r.expectIgnored(KindSampled)
	r.phase(PhaseBaking)
}

// Run ends with its ctx, though a rollback is still owed: Close is what
// waits for it.
func TestRunEndsWithItsContextDuringARollback(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	require.NoError(t, r.ctl.Abort("by hand"))
	r.expect(KindAbort)
	stuck := r.call(opWeight, 0) // never answered
	r.cancel()
	assert.ErrorIs(t, recv(t, r.done, "end of Run"), context.Canceled)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, r.ctl.Close(ctx), chartactor.ErrCloseTimeout)
	recv(t, stuck.returned, "return of the rollback's call")
}

func TestCloseLeavesNothingRunning(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	r.next()
	call := recv(t, r.metrics.calls, "metrics call")
	r.shutDown()
	recv(t, call.ctx.Done(), "cancel of the sample")
}

// An owed rollback runs on at Close, but only as long as Close's ctx allows.
func TestCloseIsBoundedByItsContext(t *testing.T) {
	r := newRig(t, nil)
	r.toBaking()
	require.NoError(t, r.ctl.Abort("by hand"))
	r.expect(KindAbort)
	stuck := r.call(opWeight, 0) // never answered

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.ErrorIs(t, r.ctl.Close(ctx), chartactor.ErrCloseTimeout)
	recv(t, stuck.ctx.Done(), "end of the rollback's context")
	recv(t, stuck.returned, "return of the rollback's call")
}

// kindless is an event the definition has no transition for.
type kindless struct{}

func (kindless) Kind() Kind { return 0 }

func TestRunEndsWhenTheDefinitionCantHandleAnEvent(t *testing.T) {
	r := newRig(t, nil)
	require.NoError(t, r.ctl.post(kindless{}))
	assert.ErrorContains(t, recv(t, r.done, "end of Run"), "unhandled event")
}

func TestNewChecksItsConfig(t *testing.T) {
	ports := func(c *Config) *Config {
		c.Cluster, c.Metrics, c.Audit = newFakeCluster(), newFakeMetrics(), newFakeAudit()
		return c
	}
	_, err := New(&Config{Plan: testPlan})
	require.ErrorContains(t, err, "needs a Cluster")
	_, err = New(ports(&Config{Plan: Plan{Steps: []int{50}}}))
	require.ErrorContains(t, err, "not 100")
	_, err = New(ports(&Config{From: &Row{Version: RowVersion}}))
	require.ErrorIs(t, err, ErrRow)
	for _, v := range []int{0, RowVersion + 1} {
		_, err = New(ports(&Config{From: &Row{Version: v, Context: populated(), Snapshot: &Snapshot{Leaves: []State{Baking, Healthy, Pending}}}}))
		require.ErrorIs(t, err, ErrRow, "version %d", v)
	}
	_, err = New(ports(&Config{From: &Row{Version: RowVersion, Context: populated(), Snapshot: &Snapshot{Leaves: []State{Baking, Healthy}}}}))
	require.ErrorIs(t, err, ErrRow, "a current row missing a region isn't completed")
}

func TestConfigDefaults(t *testing.T) {
	c := (&Config{}).withDefaults()
	assert.Equal(t, SystemClock{}, c.Clock)
	assert.Equal(t, DefaultRetry, *c.Retry)
	assert.Equal(t, DefaultPolicy, c.Policy)
	assert.NotNil(t, c.Logger)
}

// SystemClock is time.AfterFunc. A wait of no time needs no waiting.
func TestSystemClock(t *testing.T) {
	fired := make(chan struct{})
	SystemClock{}.AfterFunc(0, func() { close(fired) })
	recv(t, fired, "the real timer")
}
