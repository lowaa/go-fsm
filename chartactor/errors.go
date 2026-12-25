package chartactor

import "errors"

var (
	// ErrClosed is returned by Post, Call and Inspect after Close.
	ErrClosed = errors.New("chartactor: closed")
	// ErrDropped answers a call that the actor's end cut short: its event was
	// still queued, or its reply was deferred and hadn't come. It also
	// answers the call or Inspect in hand when a panic ends Run, and its
	// event may then have committed.
	ErrDropped = errors.New("chartactor: dropped at close")
	// ErrWithdrawn is a Call's error when its caller gave up before the actor
	// began the event: it never ran. It wraps the caller's ctx.Err().
	ErrWithdrawn = errors.New("chartactor: withdrawn before it began")
	// ErrAbandoned is a Call's error when its caller gave up after the actor
	// began the event, or while a durable event was queued: it runs on, and
	// its reply is discarded. It wraps the caller's ctx.Err().
	ErrAbandoned = errors.New("chartactor: caller stopped waiting")
	// ErrMailboxFull is returned by Post, Call and Inspect when a bounded
	// mailbox is full.
	ErrMailboxFull = errors.New("chartactor: mailbox full")
	// ErrCloseTimeout is Close's error when its ctx was done before every
	// goroutine the actor started had returned. Done says when they have.
	ErrCloseTimeout = errors.New("chartactor: close timed out")

	// ErrReplyType is CallAs's error when a reply's value isn't of the type
	// asked for.
	ErrReplyType = errors.New("chartactor: reply of the wrong type")

	errRunTwice = errors.New("chartactor: Run called twice")
)
