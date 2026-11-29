# fsmactor design

**Status:** draft for review, 2026-11-29. No code yet.

`fsmactor` is an optional package that runs a `fsm.Machine` as an actor. The machine stays pure: it decides and returns effects. The actor owns everything around it:
- the goroutine and the mailbox
- callers that want an answer
- the work effects start, and its outcomes
- shutting down

It exists because slop-bot's agent actor (WP3 d1) hand-rolled all of this, and six review passes kept finding bugs in exactly these places, not in the machine. Its requirements come from slop-bot's review of the go-fsm API before v0.1.0.

## Goals

- **One goroutine owns the machine.** Nothing else touches it, its context or its results.
- **Post and Call.** `Post` is fire and forget. `Call` waits for an answer, which may come from a later microstep, after asynchronous work.
- **Callers can give up.** A call whose caller gives up before the actor begins it is withdrawn. One already begun runs on, and its late answer is discarded.
- **Durable events are never withdrawn.** An event whose side effect is already stored (a message queued in the database) is handled even if its caller gives up.
- **Effects' work is tracked.** Slow effects run on goroutines the actor tracks, under a context it cancels. `Close` waits for them, with a bound.
- **Scoped work.** Work tied to a state is cancelled when that state is exited, so its side effect stops rather than only its outcome being ignored. Example: a `git worktree add` for a turn that's no longer happening.
- **A clean Close.** After `Close`, `Post` and `Call` report the actor as closed. Events still queued are answered as dropped, never left waiting. No goroutine started by the actor survives it, within the bound.
- **Order survives a refused commit.** Optionally, when the commit hook refuses a move, the refused events and everything that arrives after them are held, and retried in order after a wait.
- **Deterministic tests:** an injected clock, and no sleeps.

## Non-goals

- **Persistence.** The commit hook is still the owner's.
- **Supervision trees, restarts, distribution.** One actor runs one machine. Restarting a crashed actor is the owner's job.
- **Running effects in parallel by default.** Effects are handed to the owner in order, on the actor's goroutine, and the owner decides which are slow.

## API sketch

```go
// Actor runs one machine.
type Actor[S, K comparable, E fsm.HasKind[K], C fsm.Cloner[C], F any] struct{ /* unexported */ }

func New[S, K comparable, E fsm.HasKind[K], C fsm.Cloner[C], F any](cfg *Config[S, K, E, C, F]) *Actor[S, K, E, C, F]

type Config[S, K comparable, E fsm.HasKind[K], C fsm.Cloner[C], F any] struct {
    Machine  *fsm.Machine[S, K, E, C, F] // New'd or Restored, with its hooks set; Run starts it if it hasn't
    Start    E                           // the event Start is given, when Run starts it
    Runner   Runner[S, E, F]
    Clock    Clock                       // timers for retries; the real one by default
    Mailbox  int                         // queue length; Post blocks when full (default 64)
    CloseWait time.Duration              // how long Close waits for tracked work (default 5s)
    Retry    *RetryPolicy                // nil: a refused commit is returned to its caller
}

// Run is the actor's loop. It returns when ctx is done or Close is called.
func (a *Actor[...]) Run(ctx context.Context) error

// Post queues ev. It fails with ErrClosed after Close.
func (a *Actor[...]) Post(ctx context.Context, ev E, opts ...PostOption) error

// Call queues the event make builds from the call's ID, and waits for its
// reply. ctx bounds the wait: done before the actor begins the event, the
// call is withdrawn (unless Durable); done after, the caller stops waiting.
func (a *Actor[...]) Call(ctx context.Context, make func(id CallID) E, opts ...PostOption) (any, error)

func Durable() PostOption

// Inspect runs fn on the actor's goroutine, between events, with a
// read-only view: for status queries and tests. fn must not keep what it's
// given.
func (a *Actor[...]) Inspect(ctx context.Context, fn func(v fsm.View[S], c C)) error

// Close stops the actor: no more events, queued ones answered ErrDropped,
// tracked work cancelled and waited for up to CloseWait.
func (a *Actor[...]) Close() error

// Runner gets each effect, in order, on the actor's goroutine.
type Runner[S comparable, E, F any] interface {
    Run(f F, w *Work[S, E])
}

// Work is how a Runner starts slow work: fn runs on a goroutine the actor
// tracks, and the event it returns (if ok) is posted back to the actor.
type Work[S comparable, E any] struct{ /* unexported */ }

func (w *Work[S, E]) Go(fn func(ctx context.Context) (ev E, ok bool))
// GoScoped is Go, with ctx cancelled as soon as scope is no longer active
// after a microstep: work for a state stops when the state is left.
func (w *Work[S, E]) GoScoped(scope S, fn func(ctx context.Context) (ev E, ok bool))

// Reply answers a call. An effect value implementing Replier is routed to the
// call it names and isn't given to the Runner.
type Replier interface{ Reply() (id CallID, value any, err error) }

// Deferrer says the reply to a call will come later, from another
// microstep: the default reply is held back.
type Deferrer interface{ Defer() CallID }
```

## Semantics

### The loop

`Run` starts the machine if needed, then takes one event at a time from the mailbox. For each event, it does these steps in order:

1. Skip it if it's withdrawn.
2. `Fire` it.
3. Route the reply and deferral effects.
4. Hand the other effects to the `Runner`, in order.
5. Cancel scoped work whose state was exited.
6. Settle the call's default reply.

The `Runner` runs on the actor's goroutine, so effects are handled in the order the machine produced them, and quick ones (stopping a timer, queuing a message) need no goroutine. Slow ones go through `w.Go`.

### Calls and replies

- **`Call` builds its event from a `CallID`,** so the event carries it, e.g. `Attach{Call: id, Now: true}`. An action that will answer later keeps the id in the context.
- **Explicit replies:** any microstep may emit an effect implementing `Replier`. The actor delivers it to the waiting caller and forgets the id. A reply for an unknown or finished id is discarded.
- **The default reply:** when the `Fire` for a call's event finishes, the call is answered by default with its error (`nil`, or e.g. `ErrUnhandled` with the event's kind and leaves) and no value. That happens unless a `Replier` answered it, or a `Deferrer` effect named it. Simple calls need no reply effect at all.
- **Deferred calls** stay open until a `Replier` answers them, or `Close` answers them with `ErrDropped`. The default reply never fires early.
- **A caller who gives up** before the actor begins its event withdraws it: it's never fired, unless it's durable. Once begun, the event runs to completion, and the caller gets `ctx.Err()`. A late reply is discarded.

### Durable events

`Post(ctx, ev, Durable())` and `Call(..., Durable())` mark an event as durable. Its caller giving up doesn't withdraw it. Use it for an event whose cause is already stored: in slop-bot, a `Tell` whose message is already in the database. `Close` still answers a queued durable event with `ErrDropped`. The owner's store, not the actor, is what remembers it, and is replayed on restart.

### Work, scope and Close

- **`w.Go` runs work under the actor's context,** which `Close` and `Run`'s `ctx` cancel. Its outcome event is posted like any other, and dropped after `Close`.
- **`w.GoScoped(scope, fn)`** also cancels the work's context as soon as `scope` is no longer active after a microstep. The machine's own stale-outcome guards (with `fsm.Generations`) still drop a late outcome. Cancelling stops the work itself.
- **`Close`:**
  - stops the mailbox, so `Post` and `Call` return `ErrClosed`
  - answers every queued event and open call with `ErrDropped`
  - cancels the actor's context and waits up to `CloseWait` for the tracked work to return
  - returns `ErrCloseTimeout`, naming how many are still running, when the wait runs out

  The work must honour its context, as `Dialer.Dial` does in `examples/connsup`. `Close` is safe to call more than once, from any goroutine, and before `Run` has started (then `Run` starts nothing).

### A refused commit

With `Retry` set, a `Fire` that returns `ErrCommit` doesn't fail its caller at once. The actor:
1. holds the result's unprocessed events
2. holds every event that arrives after them, in order
3. retries after `Retry.After`, on the injected clock

A call among the held events is answered only when it finally runs. With `Retry` nil, a refused commit is the call's reply, and `Post`'s events are dropped, with the error passed to an `OnError` hook.

## Testing

- **A fake clock and a fake runner,** whose work blocks on channels the test controls, so every interleaving a test needs is scripted.
- **Calls:**
  - the default reply, explicit, deferred and late replies
  - withdrawal before the event begins, and a durable event that isn't withdrawn
  - giving up after the event began
- **Close:**
  - from every state: before `Run`, while idle, while handling, with work in flight and with deferred calls
  - the bound
  - `Post` and `Call` afterwards
- **Scoped work** cancelled when its state is exited, and not before.
- **Refused commits:** events held and retried in order, including a retry that's refused again.
- **`go test -race -count=200`** on the package, and a goroutine-leak check after `Close` in every test.
- **connsup is rewritten on fsmactor,** as its first user. Its own tests are the end-to-end check.

## Open questions for review

1. **Should `Inspect`** expose the context, or only the view and a snapshot? Exposing the context is convenient for status queries, but a caller might keep it.
2. **When the mailbox is full,** should `Post` block (proposed), fail, or drop the oldest non-durable event?
3. **With `Retry` nil,** should a `Post`ed event that's refused be retried by default, since its sender can't see the error? Or should it be reported through `OnError` (proposed)?
4. **A call's default reply value** is `nil`. Should a definition be able to name a value per event kind instead?
