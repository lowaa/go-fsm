package rollout

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
	"github.com/lowaa/go-statechart/chartactor"
)

type chartView = statechart.View[State]

// fakeClock is time that only moves when a test says so.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Duration
	seq     int
	created []*fakeTimer
}

type fakeTimer struct {
	c       *fakeClock
	at      time.Duration
	seq     int
	f       func()
	pending bool
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	t := &fakeTimer{c: c, at: c.now + d, seq: c.seq, f: f, pending: true}
	c.created = append(c.created, t)
	return t
}

func (t *fakeTimer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := t.pending
	t.pending = false
	return was
}

// Advance moves time on, firing the timers that fall due, in order, each on
// the caller's goroutine.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now + d
	for {
		t := c.earliestLocked(target)
		if t == nil {
			break
		}
		c.now, t.pending = t.at, false
		c.mu.Unlock()
		t.f()
		c.mu.Lock()
	}
	c.now = target
	c.mu.Unlock()
}

func (c *fakeClock) earliestLocked(by time.Duration) *fakeTimer {
	var first *fakeTimer
	for _, t := range c.created {
		if t.pending && t.at <= by && (first == nil || t.at < first.at || t.at == first.at && t.seq < first.seq) {
			first = t
		}
	}
	return first
}

// Pending is how long until each armed timer goes off, soonest first.
func (c *fakeClock) Pending() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []time.Duration
	for _, t := range c.created {
		if t.pending {
			out = append(out, t.at-c.now)
		}
	}
	slices.Sort(out)
	return out
}

// op names a Cluster method.
type op string

const (
	opCreate op = "create"
	opWeight op = "weight"
	opDelete op = "delete"
)

// fakeCluster hands each call to the test, which decides when it returns and
// how. A call ends when its context is done, as the Cluster contract asks,
// unless the test made the cluster stubborn.
type fakeCluster struct {
	calls    chan *clusterCall
	inflight atomic.Int32

	// log is each call's start and return, in order, for a test of what
	// waits for what. building counts the creates and shifts in flight, and
	// overlaps records each rollback call (a shift to 0, or a delete) that
	// started while one was.
	logMu    sync.Mutex
	log      []string
	building int
	overlaps []string

	// stubborn makes calls ignore their context until the test answers
	// them, to stage an answer that arrives after the work was cancelled.
	// release ends the stubborn ones when the test is over.
	stubborn atomic.Bool
	release  chan struct{}
	once     sync.Once

	// failReset makes a shift to 0 fail at once, as one against a canary
	// that was only part made might.
	failReset atomic.Bool
}

type clusterCall struct {
	op     op
	weight int
	ctx    context.Context
	reply  chan error
	// returned is closed once the call has returned.
	returned chan struct{}
}

func newFakeCluster() *fakeCluster {
	return &fakeCluster{calls: make(chan *clusterCall), release: make(chan struct{})}
}

func (f *fakeCluster) releaseAll() { f.once.Do(func() { close(f.release) }) }

func (f *fakeCluster) CreateCanary(ctx context.Context) error { return f.call(ctx, opCreate, 0) }
func (f *fakeCluster) SetWeight(ctx context.Context, w int) error {
	return f.call(ctx, opWeight, w)
}
func (f *fakeCluster) DeleteCanary(ctx context.Context) error { return f.call(ctx, opDelete, 0) }

func (f *fakeCluster) call(ctx context.Context, o op, weight int) error {
	c := &clusterCall{op: o, weight: weight, ctx: ctx, reply: make(chan error, 1), returned: make(chan struct{})}
	name := fmt.Sprintf("%s %d", o, weight)
	builds := o == opCreate || o == opWeight && weight != 0
	f.start(name, builds)
	f.inflight.Add(1)
	defer func() {
		f.finish(name, builds)
		f.inflight.Add(-1)
		close(c.returned)
	}()
	if o == opWeight && weight == 0 && f.failReset.Load() {
		return errBoom
	}
	done := ctx.Done()
	if f.stubborn.Load() {
		done = f.release
	}
	select {
	case f.calls <- c:
	case <-done:
		return ctx.Err()
	}
	select {
	case err := <-c.reply:
		return err
	case <-done:
		return ctx.Err()
	}
}

func (f *fakeCluster) start(name string, builds bool) {
	f.logMu.Lock()
	defer f.logMu.Unlock()
	f.log = append(f.log, name)
	switch {
	case builds:
		f.building++
	case f.building > 0:
		f.overlaps = append(f.overlaps, name)
	}
}

func (f *fakeCluster) finish(name string, builds bool) {
	f.logMu.Lock()
	defer f.logMu.Unlock()
	f.log = append(f.log, name+" returned")
	if builds {
		f.building--
	}
}

func (f *fakeCluster) overlapping() []string {
	f.logMu.Lock()
	defer f.logMu.Unlock()
	return slices.Clone(f.overlaps)
}

func (f *fakeCluster) callLog() []string {
	f.logMu.Lock()
	defer f.logMu.Unlock()
	return slices.Clone(f.log)
}

func (c *clusterCall) ok()            { c.reply <- nil }
func (c *clusterCall) fail(err error) { c.reply <- err }

// fakeMetrics hands each ErrorRate to the test, as fakeCluster does.
type fakeMetrics struct {
	calls chan *metricsCall
}

type metricsCall struct {
	ctx   context.Context
	reply chan metricsReply
}

type metricsReply struct {
	rate float64
	err  error
}

func newFakeMetrics() *fakeMetrics { return &fakeMetrics{calls: make(chan *metricsCall)} }

func (f *fakeMetrics) ErrorRate(ctx context.Context) (float64, error) {
	c := &metricsCall{ctx: ctx, reply: make(chan metricsReply, 1)}
	select {
	case f.calls <- c:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	select {
	case r := <-c.reply:
		return r.rate, r.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// fakeAudit records the rows it was given, and refuses those refuse says to.
type fakeAudit struct {
	mu     sync.Mutex
	refuse func(*Row) bool
	rows   []*Row
}

func newFakeAudit() *fakeAudit { return &fakeAudit{} }

func (a *fakeAudit) Append(_ context.Context, row *Row) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refuse != nil && a.refuse(row) {
		return errBoom
	}
	a.rows = append(a.rows, row)
	return nil
}

// down makes the store refuse every row, until up.
func (a *fakeAudit) down() { a.refuseIf(func(*Row) bool { return true }) }
func (a *fakeAudit) up()   { a.refuseIf(nil) }

func (a *fakeAudit) refuseIf(f func(*Row) bool) {
	a.mu.Lock()
	a.refuse = f
	a.mu.Unlock()
}

func (a *fakeAudit) Rows() []*Row {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.rows)
}

func (a *fakeAudit) last() *Row {
	rows := a.Rows()
	return rows[len(rows)-1]
}

const testRetryAfter = 500 * time.Millisecond

var testRetry = chartactor.RetryPolicy{After: testRetryAfter, Factor: 2, Max: 2 * time.Second}

// rig is a controller running against the fakes. The actor reports each
// event it has handled on reports, and the test reads them, so it always
// knows where the actor is without waiting for time to pass.
type rig struct {
	t       *testing.T
	ctl     *Controller
	clock   *fakeClock
	cluster *fakeCluster
	metrics *fakeMetrics
	audit   *fakeAudit
	reports chan Report
	done    chan error
	cancel  context.CancelFunc
}

func newRig(t *testing.T, with func(*Config)) *rig {
	t.Helper()
	r := &rig{
		t: t, clock: &fakeClock{}, cluster: newFakeCluster(), metrics: newFakeMetrics(),
		audit: newFakeAudit(), reports: make(chan Report, 256), done: make(chan error, 1),
	}
	retry := testRetry
	cfg := &Config{
		Plan: testPlan, Policy: testPolicy, Cluster: r.cluster, Metrics: r.metrics, Audit: r.audit,
		Clock: r.clock, Retry: &retry, Processed: func(rep Report) { r.reports <- rep },
	}
	if with != nil {
		with(cfg)
	}
	ctl, err := New(cfg)
	require.NoError(t, err)
	r.ctl = ctl
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { r.done <- ctl.Run(ctx) }()
	assert.True(t, recv(t, r.reports, "the start's report").Start)
	t.Cleanup(func() {
		r.cluster.releaseAll()
		cancel()
		r.close()
	})
	return r
}

// failAfter bounds every wait in these tests. It's never what a test
// synchronises on, which is always a channel; it only turns a broken
// scenario, whose awaited message never comes, into a failure instead of a
// hang.
const failAfter = 10 * time.Second

func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(failAfter):
		t.Fatalf("no %s within %v: the scenario is stuck", what, failAfter)
		var zero T
		return zero
	}
}

// none checks nothing is waiting on ch now.
func none[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("unexpected %s: %v", what, v)
	default:
	}
}

// expect reads the actor's next report and checks the event it handled.
func (r *rig) expect(kind Kind) Report {
	r.t.Helper()
	rep := recv(r.t, r.reports, "report")
	require.Equal(r.t, kind, rep.Event.Kind(), "handled %#v", rep.Event)
	return rep
}

func (r *rig) expectIgnored(kind Kind) {
	r.t.Helper()
	assert.True(r.t, r.expect(kind).Ignored, "ignored")
}

func (r *rig) expectRefused(kind Kind) {
	r.t.Helper()
	assert.ErrorIs(r.t, r.expect(kind).Err, statechart.ErrCommit, "refused")
}

// call reads the cluster's next call, and checks what it is.
func (r *rig) call(o op, weight int) *clusterCall {
	r.t.Helper()
	c := recv(r.t, r.cluster.calls, string(o)+" call")
	require.Equal(r.t, o, c.op)
	require.Equal(r.t, weight, c.weight)
	return c
}

func (r *rig) status(want Status) {
	r.t.Helper()
	assert.Equal(r.t, want, r.ctl.Status())
}

func (r *rig) phase(want Phase) {
	r.t.Helper()
	assert.Equal(r.t, want, r.ctl.Status().Phase)
}

// advance moves the clock and reads the reports of the events it fires.
func (r *rig) advance(d time.Duration, fired ...Kind) {
	r.t.Helper()
	r.clock.Advance(d)
	for _, k := range fired {
		r.expect(k)
	}
}

// next moves the clock to the soonest timer, and returns the Timeout it
// fired.
func (r *rig) next() Timeout {
	r.t.Helper()
	pending := r.clock.Pending()
	require.NotEmpty(r.t, pending, "no timer to go off")
	r.clock.Advance(pending[0])
	rep := r.expect(KindTimeout)
	// A timer that went off was current: one the machine stopped can't.
	assert.False(r.t, rep.Ignored, "a current timer, which a raised event the machine drops doesn't make ignored")
	return rep.Event.(Timeout)
}

// sampled answers the sample a sample timer asked for.
func (r *rig) sampled(rate float64, err error) {
	r.t.Helper()
	recv(r.t, r.metrics.calls, "metrics call").reply <- metricsReply{rate: rate, err: err}
	r.expect(KindSampled)
}

// bake runs the clock to the end of the step's bake, answering every sample
// on the way with rate.
func (r *rig) bake(rate float64) {
	r.t.Helper()
	for {
		if tm := r.next(); tm.Timer == TimerBake {
			return
		}
		r.sampled(rate, nil)
	}
}

// toBaking takes the rollout from idle to baking step 1.
func (r *rig) toBaking() {
	r.t.Helper()
	require.NoError(r.t, r.ctl.Start())
	r.expect(KindStart)
	r.phase(PhasePreparing)
	r.call(opCreate, 0).ok()
	r.expect(KindCanaryReady)
	r.phase(PhaseShifting)
	r.shifted(1)
}

// shifted answers the shift to step, which the test expects next.
func (r *rig) shifted(step int) {
	r.t.Helper()
	w := testPlan.Steps[step-1]
	r.call(opWeight, w).ok()
	r.expect(KindWeightSet)
	r.status(Status{Phase: PhaseBaking, Step: step, Weight: w, Health: Healthy})
}

// rolledBack answers the rollback's calls: the weight to 0, then the delete.
func (r *rig) rolledBack() {
	r.t.Helper()
	r.call(opWeight, 0).ok()
	r.call(opDelete, 0).ok()
	r.expect(KindRolledBack)
	r.status(Status{Phase: PhaseFailed, Step: r.ctl.Status().Step})
}

// deleted answers the rollback of a canary no traffic was ever shifted to:
// its delete, with no weight to reset.
func (r *rig) deleted() {
	r.t.Helper()
	r.call(opDelete, 0).ok()
	r.expect(KindRolledBack)
	r.status(Status{Phase: PhaseFailed})
}

// events lists the rows' events.
func events(rows []*Row) []string {
	var out []string
	for _, row := range rows {
		out = append(out, row.Event)
	}
	return out
}

// hold parks the actor inside an Inspect, so nothing queued behind it is
// handled until the returned func lets it go.
func (r *rig) hold() (letGo func()) {
	r.t.Helper()
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo = func() { once.Do(func() { close(release) }) }
	r.t.Cleanup(letGo) // a failed check mustn't leave the actor held, or Close hangs
	go func() {
		_ = r.ctl.actor.Inspect(context.Background(), func(chartView, *Context) {
			close(held)
			<-release
		})
	}()
	recv(r.t, held, "the actor's hold")
	return letGo
}

// close closes the controller, bounded so a broken scenario fails rather
// than hangs.
func (r *rig) close() {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), failAfter)
	defer cancel()
	assert.NoError(r.t, r.ctl.Close(ctx))
}

// shutDown ends the run and checks nothing is left of it.
func (r *rig) shutDown() {
	r.t.Helper()
	r.close()
	assert.NoError(r.t, recv(r.t, r.done, "end of Run"))
	assert.Empty(r.t, r.clock.Pending(), "timers left")
	assert.Zero(r.t, r.cluster.inflight.Load(), "cluster calls left")
}
