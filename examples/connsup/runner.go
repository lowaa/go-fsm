package connsup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

var errNoConn = errors.New("connsup: no connection for that attempt")

// runner does what the machine asks for. The machine only ever asks: dialling
// and pinging can fail and take time, so they run in goroutines and report
// back as events, which is the only way the outside reaches the machine.
//
// The connections live here and not in the machine's context: they have a
// lifetime and can't be cloned. The machine names one by the attempt that
// dialled it.
type runner struct {
	addr   string
	dialer Dialer
	log    *slog.Logger
	post   func(Event)
	notify func(Status)
	timers *timers

	wg    sync.WaitGroup // the dial and ping goroutines
	mu    sync.Mutex
	conns map[int]Conn
	// dials and pings are the cancel functions of the work in flight, by
	// attempt and sequence number.
	dials map[int]context.CancelFunc
	pings map[int]context.CancelFunc
}

func newRunner(cfg *Config, post func(Event), notify func(Status)) *runner {
	return &runner{
		addr: cfg.Addr, dialer: cfg.Dialer, log: cfg.Logger, post: post, notify: notify,
		timers: &timers{clock: cfg.Clock, byKey: map[string]Timer{}},
		conns:  map[int]Conn{},
		dials:  map[int]context.CancelFunc{},
		pings:  map[int]context.CancelFunc{},
	}
}

// run starts each effect, in order. It returns without waiting for any
// outcome, so the actor goes on handling events.
func (r *runner) run(ctx context.Context, effects []Effect) {
	for _, f := range effects {
		switch f := f.(type) {
		case Dial:
			r.dial(ctx, f)
		case Ping:
			r.ping(ctx, f)
		case CancelDial:
			r.cancel(r.dials, f.Attempt)
		case CancelPing:
			r.cancel(r.pings, f.Seq)
		case CloseConn:
			r.closeConn(f.Attempt)
		case StartTimer:
			r.startTimer(f)
		case StopTimer:
			r.timers.stop(string(f.Name))
		case Notify:
			r.notify(f.Status)
		}
	}
}

// start gives the work its own context, which the machine can cancel by the
// work's number. The context is registered before the goroutine starts, so a
// cancel that follows in the same batch of effects always finds it.
func (r *runner) start(ctx context.Context, inflight map[int]context.CancelFunc, n int, work func(context.Context) Event) {
	wctx, cancel := context.WithCancel(ctx)
	r.mu.Lock()
	inflight[n] = cancel
	r.mu.Unlock()
	r.async(func() {
		defer cancel()
		ev := work(wctx)
		r.mu.Lock()
		delete(inflight, n)
		r.mu.Unlock()
		// A failure of work the machine itself cancelled is stale by
		// definition, so it isn't worth an event.
		if _, failed := ev.(failure); failed && wctx.Err() != nil {
			return
		}
		r.post(ev)
	})
}

// failure is an event that reports work that did not succeed.
type failure interface{ failed() }

func (DialFailed) failed() {}
func (PingFailed) failed() {}

func (r *runner) cancel(inflight map[int]context.CancelFunc, n int) {
	r.mu.Lock()
	cancel, ok := inflight[n]
	delete(inflight, n)
	r.mu.Unlock()
	if ok {
		cancel()
	}
}

func (r *runner) dial(ctx context.Context, f Dial) {
	r.start(ctx, r.dials, f.Attempt, func(ctx context.Context) Event { return r.dialOutcome(ctx, f.Attempt) })
}

// dialOutcome keeps the connection before the event is posted, so the
// machine's answer to it (use it, or close it) always finds it. A connection
// that arrives after the dial was cancelled is kept and reported like any
// other: only the machine knows it is unwanted, and it closes it.
func (r *runner) dialOutcome(ctx context.Context, attempt int) Event {
	conn, err := r.dialer.Dial(ctx, r.addr)
	if err != nil {
		return DialFailed{Attempt: attempt, Err: err}
	}
	r.mu.Lock()
	r.conns[attempt] = conn
	r.mu.Unlock()
	return Dialled{Attempt: attempt}
}

func (r *runner) ping(ctx context.Context, f Ping) {
	r.start(ctx, r.pings, f.Seq, func(ctx context.Context) Event { return r.pingOutcome(ctx, f) })
}

func (r *runner) pingOutcome(ctx context.Context, f Ping) Event {
	r.mu.Lock()
	conn, ok := r.conns[f.Attempt]
	r.mu.Unlock()
	if !ok {
		return PingFailed{Seq: f.Seq, Err: errNoConn}
	}
	if err := conn.Ping(ctx); err != nil {
		return PingFailed{Seq: f.Seq, Err: err}
	}
	return Pinged{Seq: f.Seq}
}

// async runs f in a goroutine that close waits for.
func (r *runner) async(f func()) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		f()
	}()
}

func (r *runner) takeConn(attempt int) (Conn, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.conns[attempt]
	delete(r.conns, attempt)
	return c, ok
}

// closeConn closes in the actor's goroutine: Close is documented not to
// block, and the machine's next event shouldn't see a half-closed connection.
func (r *runner) closeConn(attempt int) {
	if c, ok := r.takeConn(attempt); ok {
		r.closeLogged(attempt, c)
	}
}

func (r *runner) closeLogged(attempt int, c Conn) {
	if err := c.Close(); err != nil {
		r.log.Warn("close connection", "attempt", attempt, "err", err)
	}
}

func (r *runner) startTimer(f StartTimer) {
	r.timers.arm(string(f.Name), f.After, func() { r.post(Timeout{Timer: f.Name, Gen: f.Gen}) })
}

// later runs f after d, as a timer of its own that close also stops.
func (r *runner) later(d time.Duration, f func()) {
	r.timers.once(d, f)
}

// close stops everything the runner started. The caller has cancelled the
// context the goroutines were given and made post give up, so they end.
// Timers go first so that none starts another goroutine.
func (r *runner) close() {
	r.timers.stopAll()
	r.wg.Wait()
	r.mu.Lock()
	left := r.conns
	r.conns = map[int]Conn{}
	r.mu.Unlock()
	for attempt, c := range left {
		r.closeLogged(attempt, c)
	}
}

// timers are the clock's pending calls, by name.
type timers struct {
	clock Clock
	mu    sync.Mutex
	byKey map[string]Timer
	n     int

	// closed is set by stopAll, and calls says how many callbacks are
	// running. A Timer's Stop can lose the race against its call, so
	// stopping alone doesn't mean the callback is over: stopAll waits for the
	// ones that began, and the ones that begin after it run nothing.
	closed bool
	calls  sync.WaitGroup
}

// guard wraps a callback so that stopAll can wait for it.
func (t *timers) guard(f func()) func() {
	return func() {
		t.mu.Lock()
		if t.closed {
			t.mu.Unlock()
			return
		}
		t.calls.Add(1)
		t.mu.Unlock()
		defer t.calls.Done()
		f()
	}
}

// arm replaces any timer of that name. The old one needn't have been
// stopped: if it already fired, its event is stale and the machine drops it.
func (t *timers) arm(key string, d time.Duration, f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if old, ok := t.byKey[key]; ok {
		old.Stop()
	}
	t.byKey[key] = t.clock.AfterFunc(d, t.guard(f))
}

func (t *timers) stop(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if old, ok := t.byKey[key]; ok {
		old.Stop()
		delete(t.byKey, key)
	}
}

// once runs f after d and forgets the timer when it has.
func (t *timers) once(d time.Duration, f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.n++
	key := fmt.Sprintf("once-%d", t.n)
	t.byKey[key] = t.clock.AfterFunc(d, t.guard(func() {
		t.mu.Lock()
		delete(t.byKey, key)
		t.mu.Unlock()
		f()
	}))
}

// stopAll stops every timer and waits for the callbacks already running. They
// end because the owner has made post give up before it calls this.
func (t *timers) stopAll() {
	t.mu.Lock()
	t.closed = true
	for key, old := range t.byKey {
		old.Stop()
		delete(t.byKey, key)
	}
	t.mu.Unlock()
	t.calls.Wait()
}
