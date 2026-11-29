package connsup

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-fsm"
)

var errBoom = errors.New("boom")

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
	was := t.pending
	t.pending = false
	t.c.mu.Unlock()
	return was
}

// Deliver runs the callback whether or not the timer was stopped: a Stop that
// lost the race against the timer going off.
func (t *fakeTimer) Deliver() { t.f() }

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

func (c *fakeClock) Last() *fakeTimer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.created[len(c.created)-1]
}

// fakeDialer hands each Dial to the test, which decides when it completes and
// how. A Dial ends when its context is done, as the Dialer contract asks,
// unless the test made the dialer stubborn.
type fakeDialer struct {
	calls    chan *dialCall
	inflight atomic.Int32

	// stubborn makes Dial ignore its context until the test answers it, to
	// stage an answer that arrives after the attempt was cancelled. release
	// ends the stubborn ones when the test is over.
	stubborn atomic.Bool
	release  chan struct{}
	once     sync.Once
}

type dialCall struct {
	addr  string
	ctx   context.Context
	reply chan dialReply
	// returned is closed once Dial has returned and no longer counts as in
	// flight.
	returned chan struct{}
}

type dialReply struct {
	conn Conn
	err  error
}

func newFakeDialer() *fakeDialer {
	return &fakeDialer{calls: make(chan *dialCall), release: make(chan struct{})}
}

func (d *fakeDialer) releaseAll() { d.once.Do(func() { close(d.release) }) }

func (d *fakeDialer) Dial(ctx context.Context, addr string) (Conn, error) {
	call := &dialCall{addr: addr, ctx: ctx, reply: make(chan dialReply, 1), returned: make(chan struct{})}
	d.inflight.Add(1)
	defer func() {
		d.inflight.Add(-1)
		close(call.returned)
	}()
	done := ctx.Done()
	if d.stubborn.Load() {
		done = d.release
	}
	select {
	case d.calls <- call:
	case <-done:
		return nil, ctx.Err()
	}
	select {
	case r := <-call.reply:
		return r.conn, r.err
	case <-done:
		return nil, ctx.Err()
	}
}

func (c *dialCall) succeed(conn Conn) { c.reply <- dialReply{conn: conn} }
func (c *dialCall) fail(err error)    { c.reply <- dialReply{err: err} }

// fakeConn hands each Ping to the test, as fakeDialer does Dial. Each Close
// is also sent on closing, as the runner closes a connection on a goroutine
// of the actor's once its ping has returned.
type fakeConn struct {
	pings    chan *pingCall
	closes   atomic.Int32
	closing  chan struct{}
	inflight atomic.Int32

	// stubborn and release are as for fakeDialer.
	stubborn atomic.Bool
	release  chan struct{}
	once     sync.Once
}

type pingCall struct {
	ctx      context.Context
	reply    chan error
	returned chan struct{}
}

func newFakeConn() *fakeConn {
	return &fakeConn{pings: make(chan *pingCall), closing: make(chan struct{}, 4), release: make(chan struct{})}
}

func (c *fakeConn) releaseAll() { c.once.Do(func() { close(c.release) }) }

func (c *fakeConn) Ping(ctx context.Context) error {
	call := &pingCall{ctx: ctx, reply: make(chan error, 1), returned: make(chan struct{})}
	c.inflight.Add(1)
	defer func() {
		c.inflight.Add(-1)
		close(call.returned)
	}()
	done := ctx.Done()
	if c.stubborn.Load() {
		done = c.release
	}
	select {
	case c.pings <- call:
	case <-done:
		return ctx.Err()
	}
	select {
	case err := <-call.reply:
		return err
	case <-done:
		return ctx.Err()
	}
}

func (c *fakeConn) Close() error {
	c.closes.Add(1)
	c.closing <- struct{}{}
	return nil
}

func (c *pingCall) succeed()         { c.reply <- nil }
func (c *pingCall) fail(err error)   { c.reply <- err }
func (c *fakeConn) closed() bool     { return c.closes.Load() > 0 }
func (c *fakeConn) closedOnce() bool { return c.closes.Load() == 1 }

// fakeStore records what it was asked to save, and fails when told to. Each
// try, failed or not, is also sent on tries, for a test to wait on a rewrite
// that runs on the actor's clock.
type fakeStore struct {
	mu    sync.Mutex
	err   error
	saved []Status
	tries chan Status
}

func newFakeStore() *fakeStore { return &fakeStore{tries: make(chan Status, 64)} }

func (s *fakeStore) Save(_ context.Context, st Status) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tries <- st
	if s.err != nil {
		return s.err
	}
	s.saved = append(s.saved, st)
	return nil
}

func (s *fakeStore) failWith(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *fakeStore) Saved() []Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Status(nil), s.saved...)
}

// The policy the scenarios use. The durations differ from each other, so
// Pending names the timers.
var testPolicy = Policy{
	ConnectTimeout: 5 * time.Second,
	PingTimeout:    3 * time.Second,
	Heartbeat:      10 * time.Second,
	BackoffBase:    time.Second,
	BackoffCap:     4 * time.Second,
	MaxAttempts:    5,
}

const testRetry = 500 * time.Millisecond

// rig is a supervisor running against the fakes. The actor reports each event
// it has handled on steps, and the test reads them, so it always knows where
// the actor is without waiting for time to pass.
type rig struct {
	t      *testing.T
	sup    *Supervisor
	clock  *fakeClock
	dialer *fakeDialer
	store  *fakeStore
	steps  chan Step
	done   chan error
	cancel context.CancelFunc
}

func newRig(t *testing.T, withStore bool) *rig {
	t.Helper()
	return newRigSaving(t, withStore, RefuseTheMove)
}

func newRigSaving(t *testing.T, withStore bool, saving Saving) *rig {
	t.Helper()
	var store *fakeStore
	if withStore {
		store = newFakeStore()
	}
	r := newRigWith(t, func(c *Config) {
		c.Saving = saving
		if store != nil {
			c.Store = store
		}
	})
	r.store = store
	return r
}

// newRigWith is the rig with its config changed by with, before New.
func newRigWith(t *testing.T, with func(*Config)) *rig {
	t.Helper()
	r := &rig{
		t: t, clock: &fakeClock{}, dialer: newFakeDialer(),
		steps: make(chan Step, 256), done: make(chan error, 1),
	}
	cfg := &Config{
		Addr: "example:1", Dialer: r.dialer, Clock: r.clock, Policy: testPolicy,
		CommitRetry: testRetry, Processed: func(s Step) { r.steps <- s },
	}
	with(cfg)
	r.sup = New(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { r.done <- r.sup.Run(ctx) }()
	t.Cleanup(func() {
		r.dialer.releaseAll()
		cancel()
		r.sup.Close()
	})
	return r
}

// failAfter bounds every wait in these tests. It's never what a test
// synchronises on, which is always a channel; it only turns a broken scenario,
// whose awaited message never comes, into a failure instead of a hang.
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

// expect reads the actor's next step and checks the event it handled. A
// stopped timer still goes off, and its stale Timeout is ignored, so those
// steps are skipped: expectIgnored reads one when a test is about them.
func (r *rig) expect(kind Kind) Step {
	r.t.Helper()
	for {
		s := recv(r.t, r.steps, "step")
		if s.Ignored && s.Event.Kind() == KindTimeout {
			continue
		}
		require.Equal(r.t, kind, s.Event.Kind(), "handled %#v", s.Event)
		return s
	}
}

func (r *rig) expectIgnored(kind Kind) {
	r.t.Helper()
	s := recv(r.t, r.steps, "step")
	require.Equal(r.t, kind, s.Event.Kind(), "handled %#v", s.Event)
	assert.True(r.t, s.Ignored, "%#v is ignored", s.Event)
}

func (r *rig) start() {
	r.t.Helper()
	require.NoError(r.t, r.sup.Start())
}

func (r *rig) stop() {
	r.t.Helper()
	require.NoError(r.t, r.sup.Stop())
}

func (r *rig) post(ev Event) {
	r.t.Helper()
	require.NoError(r.t, r.sup.post(ev))
}

// inspect waits for the actor to handle everything queued, and reads its
// context. It queues like an event, so not while events are held.
func (r *rig) inspect(fn func(c *Context)) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), failAfter)
	defer cancel()
	require.NoError(r.t, r.sup.actor.Inspect(ctx, func(_ fsm.View[State], c *Context) { fn(c) }))
}

var allTimers = []TimerName{TimerConnect, TimerBackoff, TimerHeartbeat, TimerPingTimeout}

// armed checks which of the machine's timers are current. A timer it stopped
// may still be pending on the clock, but its Timeout will be stale.
func (r *rig) armed(want ...TimerName) {
	r.t.Helper()
	var got []TimerName
	r.inspect(func(c *Context) {
		for _, name := range allTimers {
			if _, ok := c.Timers.Gen(name); ok {
				got = append(got, name)
			}
		}
	})
	assert.ElementsMatch(r.t, want, got, "armed timers")
}

// retrying checks the actor's commit retry is waiting on the clock.
func (r *rig) retrying() {
	r.t.Helper()
	assert.Contains(r.t, r.clock.Pending(), testRetry, "the retry's wait")
}

// closed waits for conn to be closed, and checks it was closed once.
func (r *rig) closed(conn *fakeConn) {
	r.t.Helper()
	recv(r.t, conn.closing, "close of the connection")
	assert.True(r.t, conn.closedOnce())
}

func (r *rig) nextDial() *dialCall {
	r.t.Helper()
	return recv(r.t, r.dialer.calls, "dial")
}

func (r *rig) status(want Status) {
	r.t.Helper()
	assert.Equal(r.t, want, r.sup.Status())
}

func (r *rig) phase(want Phase) {
	r.t.Helper()
	assert.Equal(r.t, want, r.sup.Status().Phase)
}

// advance moves the clock and reads the steps of the events it fires.
func (r *rig) advance(d time.Duration, fired ...Kind) {
	r.t.Helper()
	r.clock.Advance(d)
	for _, k := range fired {
		r.expect(k)
	}
}

// connect takes the supervisor from stopped to connected over a new conn.
func (r *rig) connect() *fakeConn {
	r.t.Helper()
	r.start()
	r.expect(KindStart)
	conn := newFakeConn()
	r.nextDial().succeed(conn)
	r.expect(KindDialled)
	r.status(Status{Phase: PhaseConnected})
	return conn
}

// shutDown ends the run and checks nothing is left of it.
func (r *rig) shutDown(cause error) {
	r.t.Helper()
	if cause == nil {
		assert.NoError(r.t, recv(r.t, r.done, "end of Run"))
	} else {
		assert.ErrorIs(r.t, recv(r.t, r.done, "end of Run"), cause)
	}
	assert.Empty(r.t, r.clock.Pending(), "timers left")
	assert.Zero(r.t, r.dialer.inflight.Load(), "dials left")
}
