package fsmactor

import "time"

// Clock is the actor's only source of time: the timers w.After and w.Later
// set, and the wait before a retry.
type Clock interface {
	// AfterFunc calls f, on a goroutine of its own, after d. The actor holds
	// a lock across AfterFunc, and across Stop, that f takes too. So AfterFunc
	// must not call f before it returns, and neither it nor Stop may wait for
	// an f that is running: such as by holding a lock of the clock's own
	// while it calls f, which AfterFunc then waits for. time.AfterFunc does
	// neither.
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a pending call from a Clock.
type Timer interface {
	// Stop prevents the call, and reports whether it did. It is false when
	// the call has already begun.
	Stop() bool
}

type realClock struct{}

func (realClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }
