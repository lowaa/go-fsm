// Package connsup is an example of go-statechart: a supervisor that keeps a network
// connection up. The machine decides, and an actor goroutine does: dialling,
// pinging and timers are effects the machine asks for, and each outcome comes
// back to it as an event.
//
// The actor is chartactor's: it runs the machine on one goroutine, tracks the
// work, and closes it all down. Everything outside the process is injected
// (Dialer, Clock, Store), so tests replace it and never wait for real time.
package connsup

import (
	"context"
	"time"

	"github.com/lowaa/go-statechart/chartactor"
)

// Conn is a live connection. Close must not block for long: Close of the
// supervisor waits for it, as it runs once the connection's last ping has
// returned, or as the supervisor shuts down.
type Conn interface {
	// Ping must return once ctx is done, with or without an answer. The
	// supervisor cancels ctx when the ping is no longer wanted, and Close of
	// the supervisor waits for every Ping, so one that ignores ctx can't be
	// shut down.
	Ping(ctx context.Context) error
	Close() error
}

// Dialer opens connections.
type Dialer interface {
	// Dial must return once ctx is done, with or without a connection. The
	// supervisor cancels ctx when the attempt is no longer wanted (it timed
	// out, or the supervisor stopped), and Close of the supervisor waits for
	// every Dial, so one that ignores ctx can't be shut down. A connection
	// must outlive ctx: it is cancelled even after a successful Dial.
	Dial(ctx context.Context, addr string) (Conn, error)
}

// Clock is the supervisor's only source of time, which the actor's timers
// and its retries use. Timer is what it returns.
type (
	Clock = chartactor.Clock
	Timer = chartactor.Timer
)

// Store persists the supervisor's status.
type Store interface {
	Save(ctx context.Context, s Status) error
}

// SystemClock is the Clock backed by package time.
type SystemClock struct{}

// AfterFunc calls f in its own goroutine after d.
func (SystemClock) AfterFunc(d time.Duration, f func()) Timer {
	return time.AfterFunc(d, f)
}
