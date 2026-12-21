package chartactor

import (
	"context"
	"sync"
	"sync/atomic"
)

// An envelope's state moves from queued to begun or withdrawn, once, by
// compare-and-swap: so of a caller giving up and the actor beginning the
// event, exactly one wins.
const (
	queued int32 = iota
	begun
	withdrawn
)

// envelope is one thing in the mailbox: an event, something to run between
// events (an Inspect, a Later), or the actor's own note that a deferred call
// was abandoned.
type envelope[E any] struct {
	ev E
	// ctx is the poster's, for withdrawal. The actor's own envelopes have
	// none, and are durable: no one can give up on them.
	ctx     context.Context
	durable bool
	call    CallID
	// inspect runs on the actor between events, for an Inspect or a Later.
	// inspected is an Inspect's answer; a Later has none.
	inspect   func(ctx context.Context)
	inspected chan error
	// abandoned names the deferred call whose caller gave up, for the actor
	// to make the Config.Abandoned event on its own goroutine.
	abandoned CallID
	state     atomic.Int32
}

// own makes an envelope for an event the actor posts itself: a work outcome,
// a timer, an Abandoned event, a held event.
func own[E any](ev E) *envelope[E] { return &envelope[E]{ev: ev, durable: true} }

// begin claims the envelope for the actor, and reports false when it was
// withdrawn: by its caller, or now, as its poster's ctx is done. The actor's
// own envelopes, the held ones among them, are durable, so they always begin.
func (e *envelope[E]) begin() bool {
	if !e.durable && e.ctx.Err() != nil {
		e.state.CompareAndSwap(queued, withdrawn)
	}
	e.state.CompareAndSwap(queued, begun)
	return e.state.Load() == begun
}

// withdraw is the caller giving up: it reports whether the event is (now)
// withdrawn, which a durable one never is.
func (e *envelope[E]) withdraw() bool {
	if e.durable {
		return false
	}
	e.state.CompareAndSwap(queued, withdrawn)
	return e.state.Load() == withdrawn
}

// mailbox is the actor's queue: unbounded, or bounded for outside posters
// only. The actor's own events (work outcomes, timers, Abandoned events) are
// never refused for room, as losing one would leave the machine waiting for
// an outcome that never comes.
type mailbox[E any] struct {
	mu    sync.Mutex
	queue []*envelope[E]
	bound int
	// held stops take while refused events wait for their retry at the
	// front, so everything behind them keeps its order.
	held   bool
	closed bool
	// ready has room for one wake-up: a put while one is pending needn't add
	// another, as the loop takes everything before it waits again.
	ready chan struct{}
}

func newMailbox[E any](bound int) *mailbox[E] {
	return &mailbox[E]{bound: bound, ready: make(chan struct{}, 1)}
}

// put queues env. outside says the poster is the owner, not the actor
// itself, so a bound applies.
func (m *mailbox[E]) put(env *envelope[E], outside bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.closed:
		return ErrClosed
	case outside && m.bound > 0 && len(m.queue) >= m.bound:
		return ErrMailboxFull
	}
	m.queue = append(m.queue, env)
	m.wake()
	return nil
}

func (m *mailbox[E]) wake() {
	select {
	case m.ready <- struct{}{}:
	default:
	}
}

// take returns the next envelope, or nil when there's none or they're held.
func (m *mailbox[E]) take() *envelope[E] {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.held || len(m.queue) == 0 {
		return nil
	}
	env := m.queue[0]
	m.queue[0] = nil
	m.queue = m.queue[1:]
	return env
}

// hold puts envs back at the front, in order, and holds the mailbox until
// release. It reports false after close, when nothing more will be taken.
func (m *mailbox[E]) hold(envs []*envelope[E]) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.queue = append(envs, m.queue...)
	m.held = true
	return true
}

func (m *mailbox[E]) release() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.held = false
	m.wake()
}

func (m *mailbox[E]) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// close refuses every later put, and returns what was queued, for the actor
// to answer.
func (m *mailbox[E]) close() []*envelope[E] {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	left := m.queue
	m.queue = nil
	return left
}
