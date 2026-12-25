# chartactor design

**Status:** agreed, 2026-11-29: revised after slop-bot's review, then approved by the user. Built, in `chartactor/`. Where this design was silent, the choices made in building it are in [Filled in while building](#filled-in-while-building). `examples/connsup` is built on it.

`chartactor` is an optional package that runs a `statechart.Machine` as an actor. The machine stays pure: it decides and returns effects. The actor owns everything around it:
- the goroutine and the mailbox
- callers that want an answer
- the work effects start, and its outcomes
- shutting down

It exists because slop-bot's agent actor (WP3 d1) hand-rolled all of this, and six review passes kept finding bugs in exactly these places, not in the machine. Its requirements come from slop-bot's review of the go-statechart API before v0.1.0.

## Goals

- **One goroutine owns the machine.** Nothing else touches it, its context or its results.
- **Post and Call.** `Post` is fire and forget. `Call` waits for an answer, which may come from a later microstep, after asynchronous work.
- **Callers can give up.** A call whose caller gives up before the actor begins it is withdrawn. One already begun runs on, and its late answer is discarded.
- **Durable events are never withdrawn.** A call's event whose side effect is already stored (a message queued in the database) is handled even if its caller gives up. A `Post`'s event is never withdrawn at all.
- **Effects' work is tracked.** Slow effects run on goroutines the actor tracks, under a context it cancels. `Close` waits for them, with a bound.
- **Scoped work, and what follows it.** Work tied to a state is cancelled when that state is exited, so its side effect stops rather than only its outcome being ignored. Example: a `git worktree add` for a turn that's no longer happening. Cancellation is asynchronous, so cleanup that must not race the work runs only after the scope's work has returned.
- **Callers that give up reach the machine.** A deferred call whose caller stops waiting is reported to the machine as an event, so it can unwind: an attach abandoned half way releases its lease.
- **Timers are tracked work too,** on the actor's clock, and stop at `Close`.
- **Status without queuing.** After each event the actor can publish the owner's status, so reading it never waits behind a busy mailbox.
- **The owner's own work, in order.** After each event the owner can schedule work of its own, such as a rewrite after a backoff when a "carry on, save later" commit hook failed a write. It runs later on the actor's goroutine, between events, so it is ordered with the commit hook's writes, and it never reaches the machine.
- **A clean Close.** After `Close`, `Post` and `Call` report the actor as closed. Events still queued are answered as dropped, never left waiting. `Close` waits within the caller's bound, and `Done` says when every goroutine the actor started has really returned, so shared resources such as the store are closed only after it.
- **Order survives a refused commit.** Optionally, when the commit hook refuses a move, the refused events and everything that arrives after them are held, and retried in order after a wait.
- **Deterministic tests:** an injected clock, and no sleeps.

## Non-goals

- **Persistence.** The commit hook is still the owner's.
- **Supervision trees, restarts, distribution.** One actor runs one machine. Restarting a crashed actor is the owner's job.
- **Running effects in parallel by default.** Effects are handed to the owner in order, on the actor's goroutine, and the owner decides which are slow.

## API sketch

```go
// Actor runs one machine.
type Actor[State, Kind comparable, Event statechart.HasKind[Kind], Ctx statechart.Cloner[Ctx], Effect any] struct{ /* unexported */ }

func New[State, Kind comparable, Event statechart.HasKind[Kind], Ctx statechart.Cloner[Ctx], Effect any](cfg *Config[State, Kind, Event, Ctx, Effect]) *Actor[State, Kind, Event, Ctx, Effect]

type Config[State, Kind comparable, Event statechart.HasKind[Kind], Ctx statechart.Cloner[Ctx], Effect any] struct {
    Machine  *statechart.Machine[State, Kind, Event, Ctx, Effect] // New'd or Restored, with its hooks set; Run starts it if it hasn't
    Start    Event                           // the event Start is given, when Run starts it
    Runner   Runner[State, Event, Ctx, Effect]
    Clock    Clock                       // for timers and retries; the real one by default
    Mailbox  int                         // 0: unbounded (the default); else Post, Call and Inspect fail with ErrMailboxFull when full
    Retry    *RetryPolicy                // nil: a refused commit is its call's reply, or OnError's for a Post
    OnError  func(ev Event, err error)       // a Post'ed event's error, which no caller is waiting for
    // Abandoned makes the event the machine is told a deferred call's caller
    // gave up with, so it can unwind; false posts nothing.
    Abandoned func(id CallID) (Event, bool)
    // AfterEvent runs on the actor after each event, once the Runner has had
    // the effects and scoped work has been cancelled, and before the call's
    // default reply: to publish a status others read without queuing, and
    // to schedule the owner's own work through h.Work, and to log the
    // event's outcome. It must not keep h.View, or keep or change h.Ctx.
    AfterEvent func(ctx context.Context, h *Handled[State, Event, Ctx])
}

// Step is what the Runner is given with each of an event's effects: the
// event, and the machine as its Fire left it. It must not keep the Step or
// View, or keep or change Ctx.
type Step[State comparable, Event, Ctx any] struct {
    Event Event
    Start bool  // after Run started the machine, or found it started: Event is Config.Start
    View  statechart.View[State]
    Ctx   Ctx
    Work  *Work[State, Event, Ctx]
}

// Handled is what AfterEvent is given: the Step, and how the event went.
type Handled[State comparable, Event, Ctx any] struct {
    Step[State, Event, Ctx]
    Err   error // the Fire's error; the call's reply, unless Held
    Held  bool  // Err is a refused commit, and the event is held for a retry
    Unprocessed []Event // the events Err left unhandled, in order; empty when Held
}

// Run is the actor's loop. It returns when ctx is done, or Stop or Close is
// called.
func (a *Actor[...]) Run(ctx context.Context) error

// Post queues ev. It fails with ErrClosed after Close. Its ctx bounds only
// the queuing: once Post returns nil, the event is never withdrawn.
func (a *Actor[...]) Post(ctx context.Context, ev Event) error

// Call queues the event make builds from the call's ID, and waits for its
// reply. ctx bounds the wait: done before the actor begins the event, the
// call is withdrawn (unless Durable); done after, the caller stops waiting.
func (a *Actor[...]) Call(ctx context.Context, make func(id CallID) Event, opts ...PostOption) (any, error)

func Durable() PostOption

// CallAs is Call with the reply's value as a T: the zero T for a reply with
// no value, and ErrReplyType, naming both types, for a value of another.
func CallAs[T any, ...](ctx context.Context, a *Actor[...], make func(id CallID) Event, opts ...PostOption) (T, error)

// Inspect runs fn on the actor's goroutine, between events: for tests and
// rare queries (AfterEvent is for status). fn must not keep or change c.
func (a *Actor[...]) Inspect(ctx context.Context, fn func(v statechart.View[State], c Ctx)) error

// Stop begins shutting down, as Close does, and returns at once: the way to
// shut down from inside, from the Runner, AfterEvent, a Later or tracked
// work, where Close would wait for the goroutine it's called on.
func (a *Actor[...]) Stop()

// Close stops the actor: no more events, queued ones and open calls answered
// ErrDropped, tracked work and timers cancelled. It waits for them until ctx
// is done, then returns ErrCloseTimeout with how many are still running.
func (a *Actor[...]) Close(ctx context.Context) error

// Done is closed when every goroutine the actor started has returned, the
// loop included: after a Close that timed out, the owner waits on it before
// closing what the work uses.
func (a *Actor[...]) Done() <-chan struct{}

// Runner gets each effect, in order, on the actor's goroutine. ctx is the
// actor's, cancelled at Close, for a quick effect that does I/O. It may Post,
// but must not Call or Inspect: they would wait for its own goroutine.
type Runner[State comparable, Event, Ctx, Effect any] interface {
    Run(ctx context.Context, f Effect, s *Step[State, Event, Ctx])
}

// Work is how a Runner starts slow work: fn runs on a goroutine the actor
// tracks, and the event it returns (if ok) is posted back to the actor.
type Work[State comparable, Event, Ctx any] struct{ /* unexported */ }

func (w *Work[State, Event, Ctx]) Go(fn func(ctx context.Context) (ev Event, ok bool))
// GoScoped is Go, with ctx cancelled as soon as scope is no longer active
// after an event: work for a state stops when the state is left.
func (w *Work[State, Event, Ctx]) GoScoped(scope State, fn func(ctx context.Context) (ev Event, ok bool))

// AfterScope runs fn, tracked like Go, once every piece of work GoScoped
// started for any of scopes has returned: cleanup that must not race that
// work, such as removing a worktree a cancelled `git worktree add` may still
// be making. With none running, it starts at once.
func (w *Work[State, Event, Ctx]) AfterScope(scopes []State, fn func(ctx context.Context) (ev Event, ok bool))

// After posts ev after d on the actor's clock. The timer is tracked and
// stopped at Close, and the Pending stops it sooner. Pair it with
// statechart.Generations, so a timer that fires after the machine has moved on is
// recognised as stale: a Stop can lose the race with the timer.
func (w *Work[State, Event, Ctx]) After(d time.Duration, ev Event) *Pending

// Later runs fn after d on the actor's clock, on the actor's goroutine
// between events: the owner's own work, which never reaches the machine. It
// isn't an event: no Fire, no replies, no AfterEvent. fn gets the current
// view and context, read-only, and w to schedule more. The timer is tracked
// and stopped at Close, and fn never begins once the loop has seen Close
// cancel the actor's context. The Pending stops it sooner.
func (w *Work[State, Event, Ctx]) Later(d time.Duration, fn func(ctx context.Context, v statechart.View[State], c Ctx, w *Work[State, Event, Ctx])) *Pending

// Pending is a timer After or Later armed.
type Pending struct{ /* unexported */ }

// Stop prevents the timer's call, and reports whether it did. It is false
// when the timer has fired or begun, or the actor has closed. An After's
// event may then be in the mailbox already, which is why the machine still
// guards against stale timeouts. Stop is safe from any goroutine, more than
// once, and on a nil or zero Pending, which stops nothing.
func (p *Pending) Stop() bool

// RetryPolicy is how a refused commit is retried.
type RetryPolicy struct {
    After  time.Duration // the wait before the first retry
    Factor float64       // each further refusal in a row multiplies the wait; below 1 means 1: a fixed wait
    Max    time.Duration // caps every wait, the first included; 0: no cap
}

// Reply answers a call. An effect value implementing Replier is routed to the
// call it names and isn't given to the Runner.
type Replier interface{ Reply() (id CallID, value any, err error) }

// Deferrer says the reply to a call will come later, from another
// microstep: the default reply is held back.
type Deferrer interface{ Defer() CallID }
```

Type parameters have descriptive names in declarations, as godoc shows them, and the same names as the core's (`State`, `Kind`, `Event`, `Ctx`, `Effect`). Method receivers use short ones. The constraints are qualified (`statechart.HasKind[Kind]`), so a parameter named `Event` can't collide with them.

## Semantics

### The loop

`Run` starts the machine if needed, then takes one event at a time from the mailbox. For each event, it does these steps in order:

1. Skip it if it's withdrawn.
2. `Fire` it.
3. Note the deferral effects, and decide the replies: a call a reply answers is answered from then on, so nothing later in the event (`Close`, a held retry) can drop or change it, though the reply itself waits. Its caller can still give up, as `Call`'s ctx bounds the wait, and gets `ErrAbandoned`.
4. Hand the other effects to the `Runner`, in order, each with the `Step`: the event, and the machine and context as the `Fire` left them, after the last microstep that committed. `Step.View` and `Step.Ctx` are the live machine and context, for the `Runner`'s own goroutine: work it starts through `Work` copies what it needs from them, and never captures them, as the machine moves on under it.
5. Cancel scoped work whose state was exited.
6. Hold the events of a refused commit, with `Retry` set.
7. Run `AfterEvent`.
8. Deliver the decided replies, in order, then the call's default reply. The delivery of the decided ones is deferred, so it happens even if the `Runner` or `AfterEvent` panics and the owner recovers.

The actor doesn't recover a panic: it ends `Run`, which closes the actor on the way out. If the owner recovers around `Run`, no caller is left waiting. A call in hand with no decided reply is answered `ErrDropped`, wherever the panic came from: a guard, an action, the commit hook, the `Runner`, `AfterEvent`. So is an `Inspect` whose `fn` panicked. Its event may have committed before the panic, so here `ErrDropped` doesn't mean the event never ran.

A caller is answered only after the step's effects have gone to the `Runner` and `AfterEvent` has run, whether by a `Replier` or by default: an answer never overtakes the effects that come before it, such as a delivery the same step emits. So a `Runner` effect must not wait for something its caller does only after its `Call` returns: that now deadlocks.

The `Runner` runs on the actor's goroutine, so effects are handled in the order the machine produced them, and quick ones (stopping a timer, queuing a message) need no goroutine. Slow ones go through `w.Go`.

### Calls and replies

- **`Call` builds its event from a `CallID`,** so the event carries it, e.g. `Attach{Call: id, Now: true}`. An action that will answer later keeps the id in the context.
- **Explicit replies:** any microstep may emit an effect implementing `Replier`. The actor delivers it to the waiting caller and forgets the id. A reply for an unknown or finished id is discarded.
- **The default reply:** when the `Fire` for a call's event finishes, the call is answered by default with its error (`nil`, or e.g. `ErrUnhandled` with the event's kind and leaves) and no value. That happens unless a `Replier` answered it, or a `Deferrer` effect named it. Simple calls need no reply effect at all.
- **Deferred calls** stay open until a `Replier` answers them, or `Close` answers them with `ErrDropped`. The default reply never fires early.
- **A caller who gives up** before the actor begins its event withdraws it: it's never fired (unless it's durable), and the caller gets `ErrWithdrawn`. Once begun, the event runs to completion, and the caller gets `ErrAbandoned` wrapping `ctx.Err()`, so it can tell "never ran" from "ran, and I stopped waiting". A late reply is discarded.
- **An abandoned deferred call reaches the machine.** When the caller of a deferred call gives up, the actor posts the event `Config.Abandoned` makes for its id. The machine can then unwind work begun for it: an attach that was waiting for a conversation to stop releases its lease and hands back. Not when a step has already decided its answer, which is only waiting for that step's effects: the call is answered, so there's nothing to unwind, and the caller just gets `ErrAbandoned`.

### Durable events

`Call(..., Durable())` marks a call's event as durable. Its caller giving up doesn't withdraw it. (A `Post`'s event is never withdrawn, which is why `Post` takes no options.) Use it for an event whose cause is already stored: in slop-bot, a `Tell` whose message is already in the database. `Close` still answers a queued durable event with `ErrDropped`. **That is safe only because the owner replays it from its store on restart:** the store, not the actor, is what remembers it. An event that isn't stored somewhere shouldn't be marked durable.

### Work, scope and Close

- **`w.Go` runs work under the actor's context,** which `Close` and `Run`'s `ctx` cancel. Its outcome event is posted like any other, and dropped after `Close`.
- **`w.GoScoped(scope, fn)`** also cancels the work's context as soon as `scope` is no longer active after a microstep. The machine's own stale-outcome guards (with `statechart.Generations`) still drop a late outcome. Cancelling stops the work itself, but not at once: the work may still be finishing when the state's exit actions have run.
- **`w.AfterScope(scopes, fn)`** is for what must come after that work: an exit action emits a cleanup effect, and the `Runner` runs it through `AfterScope`, so it starts only once the work of every scope listed has returned. The library orders them, so owners don't need a lock shared between the work and its cleanup. A rollback that deletes a canary waits for the work creating it and the work shifting traffic to it.
- **`w.After(d, ev)`** is a tracked timer on the actor's clock. It's stopped at `Close`, and its event is dropped once the actor is closed. It returns a `Pending`, whose `Stop` cancels it sooner: a state's exit action emits a stop effect, and the `Runner` stops the timer it kept. Stopping saves the timer's goroutine and the event, but can lose the race with a timer going off, so the machine's `Generations` guard is still what makes a late timeout harmless. `w.Later` returns a `Pending` too.
- **`Close`:**
  - stops the mailbox, so `Post` and `Call` return `ErrClosed`
  - answers every queued event and open call with `ErrDropped`
  - cancels the actor's context, stops its timers, and waits for the tracked work to return, until the `ctx` it was given is done
  - returns `ErrCloseTimeout`, naming how many are still running, when the wait runs out

  `Done()` is closed only once every goroutine the actor started has returned, so an owner whose `Close` timed out still knows when it's safe to close the store the work writes to. The work must honour its context, as `Dialer.Dial` does in `examples/connsup`. `Close` is safe to call more than once, from any goroutine, and before `Run` has started (then `Run` starts nothing).

### Status

`Config.AfterEvent` runs on the actor after each event, with the view and the context, for the owner to copy what others read into an atomically readable status. Reading it then never waits behind a busy mailbox: slop-bot's `agents list` reads every agent. It runs before every reply, so a caller that reads the status after its `Call` sees its own event. `Inspect` queues like an event, for tests and rare queries.

### The owner's own work

`AfterEvent` also gets the `Work`, so the owner can schedule its own work after an event. `w.Later(d, fn)` is a timer on the actor's clock whose `fn` runs on the actor's goroutine, between events, rather than on a goroutine of its own, and posts nothing to the machine. Example: slop-bot's "carry on, save later" commit hook fails a write, returns nil and marks the record dirty; `AfterEvent` sees it dirty and, unless a rewrite is already armed, arms a `Later`, which rewrites it and, if that fails too, arms another with a longer backoff. The owner keeps an "armed" flag, or every event while the record is dirty would start another chain, and stops the armed `Later` once a commit has saved the record. Both run on the actor's goroutine, so the flag needs no lock. Neither may `Call` or `Inspect` the actor, which would wait for its own goroutine; `Post` is fine. Running on the actor keeps the rewrite ordered with the commit hook's own writes, with no lock between them, and keeps it out of the definition. `Later` and `Inspect` share one mechanism: something run on the actor between events.

### After a restore

A machine `Restore`d from a snapshot runs no entry action, so nothing the entry actions start through the `Runner` is running: no timer, and no work. The snapshot saves the states and the context, not the actor's timers or goroutines, which aren't the machine's. Only the owner knows how each should start again, so the library doesn't choose.

The pattern is an event the owner posts before `Run`, such as `Recover`, handled by a `Reenter` on the composite to restart, through its deep history: it lands exactly where it was and runs every entry action again, so each timer and each piece of work an entry action starts is started again. Only those: what a transition's action started, such as a sample a timeout asked for, isn't. So a state's timers and work start in its entry actions, and what a transition starts is either re-armed by an entry too, or forgotten by the state's exit, so nothing waits for an outcome that will never come. `examples/rollout`'s Health region does both: its entry arms the sample timer that the sampling transitions re-arm, and its exit forgets a sample in flight. Per timer, the owner then picks:

- **The whole duration,** for a timer that measures a period, such as a bake ("healthy for ten minutes") or a sampling interval. It's the cautious choice, as the period is proved again after the restart. The entry action arms it as it always does. A restart loop shorter than the period means it never fires.
- **What's left,** for a deadline, such as an approval that expires at a set time. The entry action keeps the deadline in the context, which the snapshot saves, and arms the timer for the deadline less the event's time, at once when that has passed. The event that enters carries the time, as actions have no clock (design.md's Time recipe). The entry action sets the deadline only when there's none, so re-entering keeps it, and the exit action clears it, so the state's next visit gets a deadline of its own. A `Reenter` runs the exit action too, before any other, so the exit action clears it only when its event isn't the recover event: the deadline then survives the restart.

Work started again must be safe to repeat, as a restart may come after the work was done but before its outcome was saved: a traffic shift that sets a weight, not one that adds to it.

### The mailbox

The mailbox is unbounded by default. A bounded `Post` that blocked could deadlock: a `Runner` posting from the actor's own goroutine, or two actors posting to each other. With `Mailbox` set, `Post` and `Call` fail fast with `ErrMailboxFull`. Events are never dropped to make room: that would break the order the retry hold keeps, and could drop a durable event.

### A refused commit

With `Retry` set, a `Fire` that returns `ErrCommit` doesn't fail its caller at once. The actor:
1. holds the result's unprocessed events
2. holds every event that arrives after them, in order
3. retries after `Retry.After`, on the injected clock

Each refusal in a row waits longer, by `Retry.Factor`, up to `Retry.Max`: with `After` 1s, `Factor` 2 and `Max` 30s, the waits are 1s, 2s, 4s and so on to 30s. The wait goes back to `After` as soon as an event is handled without a refusal, so the next outage starts from the short wait again. A `Factor` below 1, the zero value included, keeps the wait fixed at `After`. `Max` caps every wait, the first included. The wait is `After` times `Factor` to the power of the refusals in a row before it, so it grows however small `After` is.

A call among the held events is answered only when it finally runs. With `Retry` nil, a refused commit is the call's reply. A `Post`'s event has no one waiting, so its error goes to `OnError`, and the event is dropped.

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
- **Scoped work** cancelled when its state is exited, and not before. `AfterScope` work starting only after the scope's work has returned, including work that ignores cancellation for a while.
- **Abandoned deferred calls** posting their event. `ErrWithdrawn` against `ErrAbandoned`.
- **Timers** from `After`: firing on the fake clock, and stopped at `Close`.
- **`Done`** closing only after the last straggler returns, after a `Close` that timed out.
- **`AfterEvent`** called after every event, before the default reply, with a usable `Work`; its status readable while the actor is busy.
- **`Later`** running on the fake clock, on the actor's goroutine, in order with events, never after `Close`; one re-arming itself, as a backoff, stopped at `Close`.
- **Refused commits:** events held and retried in order, including a retry that's refused again.
- **`go test -race -count=200`** on the package, and a goroutine-leak check after `Close` in every test.
- **connsup is rewritten on chartactor,** as its first user. Its own tests are the end-to-end check.

## Filled in while building

The design above was silent on these, or, in two places, couldn't be built as written. The simplest behaviour consistent with it was chosen in each case.

**A departure: scoped work is checked after each event, not each microstep.** The actor can't see microsteps: the commit hook and the observer are the owner's, set before the machine reaches the actor, and the machine has no way to read them back. So `GoScoped` work is cancelled when its scope isn't active after the event's whole `Fire`. A scope exited and entered again within one `Fire`, by a `Reenter` or a chain of raised events, counts as still active, and its work runs on. The machine's stale-outcome guards (`statechart.Generations`) still drop the outcome. Work that a re-entry must stop is ended by an effect, or scoped to a state that isn't re-entered.

**A departure: `Work` and `Runner` take `Ctx`.** `Later`'s `fn` gets the context, so `Work` needs `Ctx` among its type parameters: `Work[State, Event, Ctx]`. A `Runner` is given a `*Step`, which holds the `Work` and the context, so it takes `Ctx` too: `Runner[State, Event, Ctx, Effect]`.

**`AfterEvent`'s place.** It runs after the `Runner` has had the event's effects and scoped work of exited states has been cancelled, as `Publish` did, so it sees work the event started and stopped. It also runs after a refused commit's events are held, so `Handled.Held` can say so. And it runs before every reply, so a caller that reads what it published after its `Call` returns sees its own event.

**`GoScoped` is for the actor's goroutine.** It is meant for the `Runner`, `AfterEvent` and a `Later`. The actor checks the scopes after each event, after `AfterEvent`, and after each `Later` (and `Inspect`), so scoped work started there for a scope that isn't active is cancelled as soon as they return. Started from any other goroutine, such as from inside `w.Go` work, it is checked only at the actor's next event, `AfterEvent` or `Later`, since the machine can be read only on the actor's goroutine.

**`Later`**
- **It queues like an event,** at the back of the mailbox when it falls due, so it runs after the event in hand and before events posted after it fell due. It waits behind events held for a retry, as `Inspect` does. It isn't refused for room in a bounded mailbox, being the actor's own.
- **`fn`'s `ctx` is the actor's.** It is cancelled at `Close`.
- **`AfterEvent` doesn't run after it,** as it isn't an event. A `Later` that changes what `AfterEvent` publishes, such as whether a record is saved, publishes it itself.
- **It never begins once the loop has seen `Close` cancel the actor's context.** `Close` stops its timer. A call that lost the race to `Stop` posts nothing. One already queued is dropped with the mailbox, and one the loop takes as `Close` cancels the actor's context is dropped instead of run. One the loop has begun before that finishes, as the event in hand does.

**Calls and replies**
- **A `CallID` from a previous actor never matches.** Each actor starts its ids at a random 64-bit value (from `crypto/rand`), not at 1. An owner keeps a deferred call's id in the context, and the commit hook saves it, so after a restart a restored context can still name a call of the old actor. With ids that restarted at 1, a reply the machine then sends for it would reach an unrelated caller of the new actor; now it names no call, and is discarded.
- **The routing is two passes** over the result's effects: every `Replier` and `Deferrer` first, then the rest to the `Runner`. The replies are delivered last, after `AfterEvent` (step 8). A value that is both is a `Replier`. A `Deferrer` naming an unknown or answered call is ignored. A reply in the same `Fire` as its deferral answers the call.
- **A durable call whose caller gives up while it's still queued** gets `ErrAbandoned`, not `ErrWithdrawn`: it will run. If it later defers, the actor posts its `Abandoned` event then.
- **`ErrWithdrawn` and `ErrAbandoned` wrap `ctx.Err()`,** so `errors.Is(err, context.DeadlineExceeded)` works too.
- **`Config.Abandoned` runs on the actor's goroutine.** The caller giving up queues a note, and the actor makes the event when it takes the note. So no owner code runs on a caller's goroutine.
- **`Inspect` is withdrawn and abandoned as a `Call` is,** and `Close` answers a queued one `ErrDropped`. Given up after the actor began it, it returns `ErrAbandoned` while `fn` may still be running, so `fn` must not write to the caller's variables unless the caller waits for it some other way.

**Errors and `OnError`**
- **Raised events an error leaves unhandled are dropped, and `AfterEvent` is told which.** When a microstep fails, its event and every raised event queued behind it come back in the result's `Unprocessed`. Unless `Retry` holds them, the actor drops them and gives them to `AfterEvent` in `Handled.Unprocessed`, in order, for the owner to log or `Post` again. `OnError` is still called once, with the event that was posted, not the raised one that failed.
- **`OnError` gets every error no caller is waiting for:** a `Post`'s, and those of the actor's own events: work outcomes, timers, `Abandoned` events. It runs only on the actor's goroutine, so `Close` doesn't give it the `Post`s it drops.
- **The refused commit part way through a chain.** `Fire` returns `ErrCommit` with the refused event and those queued behind it in `Unprocessed`, and the microsteps before it stand. The call goes with the first held event, the refused one. Its reply is that event's error when the retry finally runs it. Each held event is retried as a `Fire` of its own.
- **`Retry` waits `After`, times `Factor` for each refusal in a row, up to `Max`.** A zero `After` retries at once, still through the clock; the count starts again once an event goes through.

**The mailbox**
- **The bound applies to the owner only:** `Post`, `Call` and `Inspect`. The actor's own events are never refused for room: refusing a work outcome would leave the machine waiting for an outcome that never comes. They're bounded anyway, by the work in flight.
- **The bound counts everything queued:** held events, `Inspect`s, the actor's own events and due `Later`s, and withdrawn events the actor hasn't skipped yet.
- **The hold is the mailbox's.** The refused events go back at its front, and it stops handing out events until the retry timer releases it. So `Inspect` waits behind held events too, and `Close` drops them with the rest.

**Work and timers**
- **`AfterScope` waits for the work `GoScoped` started for its scopes before the call,** not for later work: the cleanup of one visit to a state doesn't wait for the next. Its `fn` runs under the cleanup context described next, not the scope's or the actor's.
- **The work's outcome is posted before it counts as returned,** so the cleanup's event always follows the work's.
- **Cleanup that is owed still runs, and can still do its work.** An `AfterScope` registered before `Close` runs once the work returns, and `Done` waits for it. Its context isn't the actor's, which `Close` cancels at once, or the design's own example, a `git worktree remove` after a cancelled `git worktree add`, would fail at shutdown. It is `context.WithoutCancel` of the actor's, so it keeps its values, and it ends when the `ctx` given to `Close` is done, or at `Done`. Its event is dropped. Only a `Close` bounds it: after `Stop`, or `Run`'s `ctx` ending, a cleanup that waits on its context waits until a `Close` with a bound comes, so shutting down from there, call `Close(ctx)` too. With several `Close`s, the first `ctx` to end ends it, for good.
- **After `Close`, `Work` starts nothing:** `Go`, `GoScoped`, `AfterScope`, `After` and `Later` do nothing.
- **A timer whose `Stop` lost the race** against its call posts nothing after `Close`, and `Done` waits for a call that had begun.
- **`Clock`** is `AfterFunc(d, f) Timer`, with `Timer` an interface with `Stop() bool`, as `time.AfterFunc` returns. The actor calls the clock outside its own lock, so a clock may call `f` on any goroutine, before `AfterFunc` returns included, and `Stop` may wait for an `f` that is running: a fake clock needn't be careful. Whether a timer's call runs is decided by whoever takes the timer's key first: the call, a `Stop` or `Close`. So a `Stop` made after the clock began the call, but before the call reached the actor, still wins.

**Starting, running and closing**
- **`Run` starts the machine** with `Config.Start`, unless `Start` returns `ErrStarted` (a `Restore`d machine). The result is handled like an event's, and `AfterEvent` runs after it.
  - If the initial commit is refused, nothing has started: `Run` returns the error, and closes the actor. `Retry` doesn't apply, as a retry would `Fire` the start event rather than `Start`.
  - If the machine started but a raised event failed, the error is `OnError`'s, as for a `Post`, or held under `Retry`.
- **`Run` returns nil after `Stop` or `Close`, and `ctx.Err()` when its `ctx` is done.** Either way the actor is closed. A second `Run` returns an error, and a `Run` after `Close` returns nil at once.
- **Close and the event in hand.** `Close` answers the queued events and the deferred calls at once. The event the actor is handling finishes, and its call gets its normal reply. A deferral it makes after `Close` is answered `ErrDropped` at once, as no reply can come.
- **`ErrCloseTimeout` wraps the `ctx` error** too, and counts the loop among what's still running.
- **`Close` from the actor's own goroutine** (a `Runner`, `AfterEvent`, a `Later`, the commit hook), or from work it tracks (`w.Go` and the rest), can't see that goroutine return, so it waits for all of its `ctx`, and returns `ErrCloseTimeout`. **`Stop`** is the way to shut down from there: it begins the shutdown `Close` does and returns at once, and `Done` says when it's over.
- **`Done` is never closed before `Close` or the end of `Run`.** After a `Close` before `Run`, it's closed at once.

**`AfterEvent`** runs after every event the machine handled, a failed one included. It doesn't run for a withdrawn event, an `Inspect`, a `Later`, or an `Abandoned` that posted nothing.

**Testing.** The package's tests (`chartactor/*_test.go`) cover the list in Testing above; connsup's own tests are the end-to-end check. Every test ends with a leak check: `Close`, then `Done`, no goroutine the actor tracks, no armed timer and no scoped work left. It counts what the actor tracks, not the runtime's goroutines, so a goroutine the actor started without counting would pass it. Every goroutine the package starts is in `work.go`, and each is counted.

## Decisions from review

slop-bot's review (2026-11-29) answered the open questions:

1. **`Inspect` exposes the context,** with the rule that `fn` must not keep or change it. `Publish` (now `AfterEvent`) is the hot path for status, so `Inspect` is for tests and rare queries.
2. **The mailbox is unbounded by default.** With a bound set, `Post` fails fast with `ErrMailboxFull`, and nothing is ever dropped.
3. **A refused `Post` with no `Retry`** is reported through `OnError`.
4. **A call's default reply value is `nil`.** A value comes from an explicit `Replier`.

The review also added these, all now in the design:
- `AfterScope`, as scoped cancellation alone doesn't order cleanup after the work
- `Abandoned`, so the machine is told when a deferred call's caller gives up
- `ErrWithdrawn` and `ErrAbandoned`
- `Close(ctx)` and `Done`
- tracked timers through `w.After`
- a context for `Runner.Run`
- `Publish`

From the independent review of chartactor, 2026-11-29:
- **`Post`'s ctx bounds only the queuing.** Once `Post` returns nil, its event is never withdrawn; a `ctx` already done makes `Post` return its error and queue nothing. Withdrawal is for `Call`, whose caller is waiting. Otherwise an HTTP handler passing its request's `ctx` to `Post` would have its event silently dropped once the handler returned. So `Durable` is for `Call` only, and `Post` takes no options.

- **`Stop()`, a shutdown that doesn't wait.** It begins the shutdown, as `Close` does, and returns at once; `Close(ctx)` is `Stop` and then the wait. It is safe from the `Runner`, `AfterEvent`, a `Later` and tracked work, where `Close` would wait for its own goroutine, so it is the way to shut down from inside: on a fatal error, say.

- **`CallAs[T]`,** a generic helper over `Call` that type-asserts the reply's value (a reply with an error is that error, and any value with it is dropped), so a caller needn't, and gets `ErrReplyType`, naming both types, on a mismatch rather than a panic or a silent zero. A reply with no value, such as the default one, is `T`'s zero value. `T` is the one type argument to give; the rest are inferred from the actor.

- **Documented, not changed:** an `Inspect` given up after the actor began it returns `ErrAbandoned` while `fn` may still run, so `fn` mustn't write to the caller's variables; and `AfterEvent` doesn't run after a `Later`, so a `Later` that changes the status republishes it itself.
- **Later, not now:** a backoff for `RetryPolicy`, which waited the same `After` before every retry. v0.4 added `Factor` and `Max`.

From slop-bot's adoption draft, 2026-11-29: after an event, the owner had nowhere to schedule its own work. Publish got no `Work`, the commit hook can't emit, and `w.After` posts to the machine, so a "carry on, save later" rewrite after a backoff would have had to be modelled in the definition. So `Config.Publish` became `Config.AfterEvent`, which also gets the `Work`, and `w.Later` was added: an owner-side timer whose function runs on the actor's goroutine between events, and posts nothing to the machine.

From the user, 2026-11-29:
- **Owed cleanup at Close is bounded only by `Close`'s ctx.** There's one limit, set by the caller. When it runs out, `Close` returns `ErrCloseTimeout`, the owed cleanup's context is cancelled, and `Done` says when everything has returned. A separate cleanup timeout would be a second limit that could disagree with the first.
- **`TestRandomInterleavings` keeps its sleeps.** They only vary the interleavings; every assertion waits on channels and locks, not on time. It's kept as long as it stays fast: about 1.5s, or 3s under `-race`. It's also why `chartactor`'s coverage varies a little between runs, so its coverage baseline isn't pruned upward from one run.
- **Retries back off,** by `RetryPolicy.Factor` up to `Max`, starting again from `After` once an event goes through (v0.4).
- **`After` and `Later` return a `Pending`,** whose `Stop` cancels the timer (v0.4). A stopped timer still needs the machine's stale-timeout guard, as `Stop` can lose the race.

**Changes, from slop-bot and the rollout example, approved by the user (v0.7):**
- **The `Runner` is given a `Step`,** not just the `Work`: the event, and the machine and context as its `Fire` left them. An effect that needed the state just committed, such as publishing a status with the delivery it starts, had to wait for `AfterEvent`. `Handled` embeds the `Step`, so the two say the same of the event. The view is the machine after the whole `Fire`, its raised events included, as the actor hands effects over only once `Fire` returns.
- **`AfterScope` takes several scopes:** cleanup that must wait for the work of two states, as a rollback waits for the canary's create and its traffic shift, needed one `AfterScope` per scope and a counter, which the rollout example carried.

**A change, from slop-bot, approved by the user (v0.6.2): an explicit reply waits for its step's effects.** A `Replier` used to be answered in step 3, before the `Runner` had the step's other effects, so a caller could see its answer before a delivery the same step emitted had been handed off, as slop-bot's hand-back did under load. Replies now go out in step 8 with the default one, so every answer follows its step's effects and `AfterEvent`.
