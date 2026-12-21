package chartactor

import "time"

// Clock is the actor's only source of time: the timers w.After and w.Later
// set, and the wait before a retry.
type Clock interface {
	// AfterFunc calls f after d. It may call f on any goroutine, before it
	// returns included, as a fake clock firing a zero wait might, and Stop
	// may wait for an f that is running.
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
