// Package connsup is an example of go-fsm: a supervisor that keeps a network
// connection up. The machine decides, and an actor goroutine does: dialling,
// pinging and timers are effects the machine asks for, and each outcome comes
// back to it as an event.
//
// Everything outside the process is injected (Dialer, Clock, Store), so tests
// replace it and never wait for real time.
package connsup

import (
	"context"
	"time"
)

// Conn is a live connection. Close must not block for long: the actor calls
// it from its own loop.
type Conn interface {
	Ping(ctx context.Context) error
	Close() error
}

// Dialer opens connections.
type Dialer interface {
	Dial(ctx context.Context, addr string) (Conn, error)
}

// Timer is a pending call from a Clock.
type Timer interface {
	// Stop prevents the call and reports whether it did. It is false when the
	// call already started, so a stopped timer can still deliver.
	Stop() bool
}

// Clock is the supervisor's only source of time.
type Clock interface {
	AfterFunc(d time.Duration, f func()) Timer
}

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
