package fsmactor

import "time"

// Clock is the actor's only source of time: the timers w.After sets, and the
// wait before a retry.
type Clock interface {
	// AfterFunc calls f, on a goroutine of its own, after d. It must not call
	// f before it returns: the actor holds a lock while it arms a timer.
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
