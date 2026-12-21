package chartactor

import (
	"crypto/rand"
	"encoding/binary"
	"sync"
)

// CallID names a call, so the event it builds carries it, and a later
// microstep can answer it. The zero CallID is never a call's. Each actor
// starts its ids at a random point, so an id saved in a context by an earlier
// actor, before a restart, never names a call of this one: its stale reply is
// discarded rather than reaching an unrelated caller.
type CallID uint64

// Replier is an effect that answers a call. The actor routes it to the caller
// waiting on id, and doesn't give it to the Runner. It delivers it last, once
// the step's other effects have gone to the Runner and AfterEvent has run, so
// a caller never sees its answer before what came before it. A reply for an
// id that is unknown, or already answered, is discarded.
type Replier interface {
	Reply() (id CallID, value any, err error)
}

// Deferrer is an effect saying the reply to a call will come later, from
// another microstep's Replier: the call's default reply is held back. The
// actor doesn't give it to the Runner.
type Deferrer interface {
	Defer() CallID
}

type reply struct {
	value any
	err   error
}

// openCall is a call no one has answered yet.
type openCall struct {
	// replies has room for the one answer, so whoever answers never waits
	// for the caller, who may have gone.
	replies   chan reply
	deferred  bool
	abandoned bool
	// claimed is set once a step's reply has decided the answer, which is
	// delivered at the end of the step: nothing else may answer or drop the
	// call then, but its caller may still give up.
	claimed bool
}

// calls are the open calls, by id. Everything that answers a call goes
// through here, under one lock, so a call is answered at most once, and of
// a deferral and its caller giving up, whichever comes second sees both.
type calls struct {
	mu     sync.Mutex
	last   CallID
	open   map[CallID]*openCall
	closed bool
	// abandon tells the actor that a deferred call's caller has gone. It is
	// nil when Config.Abandoned is.
	abandon func(CallID)
}

func newCalls(abandon func(CallID)) *calls {
	return &calls{open: map[CallID]*openCall{}, abandon: abandon, last: randomCallID()}
}

// randomCallID is where an actor's ids start. 64 random bits make a clash
// with an earlier actor's ids, which run on from their own start, vanishingly
// unlikely.
func randomCallID() CallID {
	var b [8]byte
	// crypto/rand.Read never fails: it panics if the system's source can't
	// be read.
	_, _ = rand.Read(b[:])
	return CallID(binary.LittleEndian.Uint64(b[:]))
}

func (c *calls) add() (CallID, <-chan reply) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last++
	if c.last == 0 { // the zero CallID is no call's
		c.last++
	}
	oc := &openCall{replies: make(chan reply, 1)}
	c.open[c.last] = oc
	return c.last, oc.replies
}

// remove forgets a call no one will answer, and reports whether it was still
// open.
func (c *calls) remove(id CallID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.open[id]
	delete(c.open, id)
	return ok
}

// claim decides a call's answer now, so nothing else can answer or drop
// it, and returns the reply to deliver once the step's effects have run; nil
// when the call isn't open, or is already claimed. The call stays open, so
// its caller can still give up.
func (c *calls) claim(id CallID, value any, err error) *claimed {
	c.mu.Lock()
	defer c.mu.Unlock()
	oc, ok := c.open[id]
	if !ok || oc.claimed {
		return nil
	}
	oc.claimed = true
	return &claimed{calls: c, id: id, oc: oc, r: reply{value: value, err: err}}
}

// claimed is a reply decided but not yet delivered.
type claimed struct {
	calls *calls
	id    CallID
	oc    *openCall
	r     reply
}

// deliver hands the reply over, unless the caller has given up. The channel
// has room for it, and nothing else sends on it, as the call was claimed.
func (cl *claimed) deliver() {
	c := cl.calls
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open[cl.id] == cl.oc {
		delete(c.open, cl.id)
		cl.oc.replies <- cl.r
	}
}

func (c *calls) answer(id CallID, value any, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answerLocked(id, reply{value: value, err: err})
}

func (c *calls) answerLocked(id CallID, r reply) {
	if oc, ok := c.open[id]; ok && !oc.claimed {
		delete(c.open, id)
		oc.replies <- r
	}
}

// settle gives a call its default reply, unless it was deferred.
func (c *calls) settle(id CallID, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if oc, ok := c.open[id]; ok && !oc.deferred {
		c.answerLocked(id, reply{err: err})
	}
}

// deferral holds back a call's default reply. After Close no reply can come,
// so it is answered ErrDropped at once.
func (c *calls) deferral(id CallID) {
	c.mu.Lock()
	oc, ok := c.open[id]
	gone := ok && !oc.claimed && oc.abandoned && !c.closed
	switch {
	case !ok, oc.claimed: // a claimed call is answered: there's nothing to defer
	case c.closed:
		c.answerLocked(id, reply{err: ErrDropped})
	case oc.abandoned:
		delete(c.open, id)
	default:
		oc.deferred = true
	}
	c.mu.Unlock()
	if gone {
		c.abandoned(id)
	}
}

// giveUp records that a call's caller has stopped waiting. It reports false
// when the call was answered first, so the caller takes that reply instead.
func (c *calls) giveUp(id CallID) bool {
	c.mu.Lock()
	oc, ok := c.open[id]
	gone := ok && oc.deferred && !oc.claimed
	switch {
	case !ok:
		c.mu.Unlock()
		return false
	case oc.claimed:
		// Its answer is decided but waits for the step's effects: the caller
		// needn't, and the delivery finds it gone.
		delete(c.open, id)
	case gone:
		// No reply will reach anyone, so forget it now.
		delete(c.open, id)
	default:
		oc.abandoned = true
	}
	c.mu.Unlock()
	if gone {
		c.abandoned(id)
	}
	return true
}

func (c *calls) abandoned(id CallID) {
	if c.abandon != nil {
		c.abandon(id)
	}
}

// close answers the deferred calls ErrDropped. A call that is queued is
// answered as the mailbox is drained, and the one being handled by the
// actor's loop when it settles.
func (c *calls) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for id, oc := range c.open {
		if oc.deferred {
			c.answerLocked(id, reply{err: ErrDropped})
		}
	}
}
