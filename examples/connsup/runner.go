package connsup

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/lowaa/go-statechart/chartactor"
)

var errNoConn = errors.New("connsup: no connection for that attempt")

type (
	work    = chartactor.Work[State, Event, *Context]
	step    = chartactor.Step[State, Event, *Context]
	handled = chartactor.Handled[State, Event, *Context]
)

// runner does what the machine asks for, as the actor's chartactor.Runner.
// Dialling and pinging can fail and take time, so they run as the actor's
// tracked work, and report back as events: the only way the outside reaches
// the machine.
//
// Each is scoped to the state that wants it, so leaving Connecting cancels
// the dial and leaving Pinging the ping: the machine has no cancel effects to
// emit. A dial that ignores the cancel for a while still ends, and a
// connection it makes then is reported like any other, for the machine to
// close as stale.
//
// The connections live here and not in the machine's context: they have a
// lifetime and can't be cloned. The machine names one by the attempt that
// dialled it.
type runner struct {
	addr   string
	dialer Dialer
	log    *slog.Logger

	mu    sync.Mutex
	conns map[int]Conn

	// timers are the timers running, by name. Only Run touches them, on the
	// actor's goroutine, so they need no lock.
	timers map[TimerName]*chartactor.Pending
}

func newRunner(cfg *Config) *runner {
	return &runner{
		addr: cfg.Addr, dialer: cfg.Dialer, log: cfg.Logger,
		conns: map[int]Conn{}, timers: map[TimerName]*chartactor.Pending{},
	}
}

// Run starts one effect, on the actor's goroutine, and returns without
// waiting for any outcome, so the actor goes on handling events.
func (r *runner) Run(_ context.Context, f Effect, s *step) {
	w := s.Work
	switch f := f.(type) {
	case Dial:
		w.GoScoped(Connecting, func(ctx context.Context) (Event, bool) { return r.dial(ctx, f.Attempt) })
	case Ping:
		w.GoScoped(Pinging, func(ctx context.Context) (Event, bool) { return r.ping(ctx, f) })
	case CloseConn:
		r.closeConn(f, w)
	case StartTimer:
		// The machine stops a timer before arming it again, as every exit
		// emits StopTimer; this keeps one timer per name regardless.
		r.stopTimer(f.Name)
		r.timers[f.Name] = w.After(f.After, Timeout{Timer: f.Name, Gen: f.Gen})
	case StopTimer:
		r.stopTimer(f.Name)
	}
}

func (r *runner) stopTimer(name TimerName) {
	if p, ok := r.timers[name]; ok {
		p.Stop()
		delete(r.timers, name)
	}
}

// dial keeps the connection before its event is posted, so the machine's
// answer to it (use it, or close it) always finds it. A connection that
// arrives after the dial was cancelled is kept and reported like any other:
// only the machine knows it is unwanted, and it closes it. A failure of a
// dial the machine cancelled is stale by definition, so it isn't worth an
// event.
func (r *runner) dial(ctx context.Context, attempt int) (Event, bool) {
	conn, err := r.dialer.Dial(ctx, r.addr)
	if err != nil {
		return DialFailed{Attempt: attempt, Err: err}, ctx.Err() == nil
	}
	r.mu.Lock()
	r.conns[attempt] = conn
	r.mu.Unlock()
	return Dialled{Attempt: attempt}, true
}

func (r *runner) ping(ctx context.Context, f Ping) (Event, bool) {
	r.mu.Lock()
	conn, ok := r.conns[f.Attempt]
	r.mu.Unlock()
	if !ok {
		return PingFailed{Seq: f.Seq, Err: errNoConn}, ctx.Err() == nil
	}
	if err := conn.Ping(ctx); err != nil {
		return PingFailed{Seq: f.Seq, Err: err}, ctx.Err() == nil
	}
	return Pinged{Seq: f.Seq}, true
}

// closeConn closes the connection only once any ping on it has returned:
// leaving Connected leaves Pinging too, and its cancelled ping may still be
// finishing. It stays in the map until then, so if Close comes first and
// the cleanup never runs (Work starts nothing after Close), close still
// finds it. The machine never pings an attempt it has left, so nothing uses
// it meanwhile.
func (r *runner) closeConn(f CloseConn, w *work) {
	w.AfterScope([]State{Pinging}, func(context.Context) (Event, bool) {
		if conn, ok := r.take(f.Attempt); ok {
			r.closeLogged(f.Attempt, f.Reason, conn)
		}
		return nil, false
	})
}

func (r *runner) take(attempt int) (Conn, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.conns[attempt]
	delete(r.conns, attempt)
	return c, ok
}

func (r *runner) closeLogged(attempt int, reason string, c Conn) {
	if err := c.Close(); err != nil {
		r.log.Warn("close connection", "attempt", attempt, "reason", reason, "err", err)
	}
}

// close closes the connections left over: those dialled after the actor
// closed, whose event was dropped, and the live one if the supervisor was
// never stopped. The caller waits for the actor's Done first, so no work is
// still adding to them.
func (r *runner) close() {
	r.mu.Lock()
	left := r.conns
	r.conns = map[int]Conn{}
	r.mu.Unlock()
	for attempt, c := range left {
		r.closeLogged(attempt, "shut down", c)
	}
}
