# go-fsm design

**Status:** draft, 2026-11-29. Every open question is answered (see Decisions). API prototypes are in `prototypes/`; no library code yet.
**Module:** `github.com/lowaa/go-fsm`
**First user:** slop-bot's agents, after WP3 of the slop-bot tech-debt plan. Its inventory (`~/workspace/docs/go-fsm-agent-inventory.md`) supplies the requirements this design is checked against.

## Goals

go-fsm is a statechart library for Go: typed, deterministic, and easy to test. A machine's whole behaviour is in one definition, which can be read, validated and drawn.

It must support:

- **Mealy and Moore actions together:** actions on transitions, and entry and exit actions on states.
- **Requested effects:** a transition or action can ask its owner to run something, such as I/O or slow work, instead of doing it inside the machine. The machine returns the effects; the owner runs them and reports back with events.
- **Transition guards:** pure functions of the context and the event.
- **Entry and exit actions.**
- **Self-transitions, both kinds:** an *external* one exits and re-enters the state, and an *internal* one runs only its action.
- **Hierarchical states:** a composite state has children and an initial child. An event a child doesn't handle bubbles up to its ancestors, so a shared reaction is declared once.
- **Parallel regions:** a parallel state's children are regions that are all active at once. slop-bot's agents need three (activity, lifecycle and turn), with guards that read across them.
- **A typed context:** the data guards read and actions change, owned by the machine instance.
- **History states, deep and shallow:** re-entering a composite through its history state returns to what was active inside it when it was last exited. Deep history restores the whole nested configuration, regions included; shallow history restores the direct child only.
- **Restoring a saved snapshot:** a machine can start from a saved configuration and history, without running entry actions, for resuming after a restart.
- **Saving before acting:** a commit hook runs after a transition is chosen and before any action. If it fails, nothing has run and the state is unchanged.

## Non-goals (v1)

These are left out to keep v1 small. Where the design leaves room for one, that's noted.

- **SCXML compliance, or loading machines from XML or JSON.** Machines are Go code.
- **Timers and delayed events.** The caller owns time and fires its own events; an entry action may start a timer that later fires one.
- **Goroutines, locking or async actions.** A machine is driven by one goroutine, its owner's.
- **Storing state.** The commit hook is the caller's code; go-fsm stores nothing.
- **Generated code.**
- **Durable effects.** Static effects are known before the commit, so a later version could let the commit hook store them with the state change (an outbox), and they'd still run after a crash. That would give at-least-once delivery, so those effects would have to be idempotent. Dynamic effects are only known once actions run, so they couldn't be stored that way. The design leaves room for this: static effects are already separate from dynamic ones.

## Concepts

| Term | Meaning |
|---|---|
| **Definition** | The machine's states, transitions, guards and actions. It's built once, validated, then immutable and safe to share. |
| **Machine** | One instance of a definition: its configuration, its context, and a queue of raised events. |
| **State** | It is one of five kinds: a *leaf*; a *composite*, with children and exactly one active; a *parallel* state, whose children (regions) are all active at once; a *choice*, a transient pseudo-state resolved by guards the moment it's entered; or a *history* pseudo-state, which re-enters what its parent last had active. |
| **History record** | What a composite or parallel state had active inside it when it was last exited, kept per machine instance for its history state. |
| **Snapshot** | A configuration plus its history records: everything `Restore` needs to rebuild a machine. |
| **Region** | A child of a parallel state. Each region is a composite with its own initial state. The regions are all active at once and each has its own active state, so an agent can be `Working` in its activity region, `Draining` in its lifecycle region and `Turning` in its turn region, all at the same time. Without regions, every combination would need a state of its own. |
| **Configuration** | The set of active states. It has one active leaf per active region, and every ancestor of an active state is active. |
| **Event** | A value carrying a *kind*, which transitions match on, and a payload that guards and actions read. |
| **Context** | The instance's data, of type `Ctx`. Guards read it; actions may change it. |
| **Effect** | A value of type `Effect` that a transition or action emits for the owner to run, e.g. `StopConversation{Force: false}`. The machine never runs effects itself. |
| **Microstep** | Handling one event: choose the transitions, commit, then run the exit, transition and entry actions. |
| **Run-to-completion** | `Fire` handles its event, then every event the actions raised, before it returns. |

## API sketch

The API is illustrative; names are open to review. The prototypes in `prototypes/` compile against it.

A definition is data: a `Spec` of states and transitions, written as struct literals. Each row stands alone, so a search for an event kind or a state finds every row that involves it, with its source and target, and a row is added or changed without regard to where it sits. People see the hierarchy in the diagram `Mermaid()` draws, and in the text listing `Describe()` prints (see Introspection). A nested builder could be added later, as a front end that produces the same `Spec`.

```go
// An event knows its kind; transitions match on the kind.
type HasKind[Kind comparable] interface{ Kind() Kind }

// The type parameters are the caller's types for states, event kinds, events,
// the context and effects.
type Definition[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any] struct{ /* unexported */ }

func Define[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any](
    spec *Spec[State, Kind, Event, Ctx, Effect]) (*Definition[State, Kind, Event, Ctx, Effect], error)

def, err := fsm.Define(&spec{
    Root: Agent,
    States: []state{
        {ID: Agent, Type: fsm.Parallel},                              // its children are regions
        {ID: Activity, Parent: Agent, Type: fsm.Composite, Initial: Live},
        {ID: Live, Parent: Activity, Type: fsm.Composite, Initial: Busy},
        {ID: Busy, Parent: Live, Type: fsm.Composite, Initial: Working},
        {ID: Working, Parent: Busy,
            Entry: []action{startTurnTimer}, Exit: []action{stopTurnTimer}},
        {ID: AfterAttach, Parent: Live, Type: fsm.Choice, Branches: []branch{
            {When: hasOpenAsk, To: WaitingUser},                      // tried in order: the first that passes wins
            {When: isWorkingTicket, To: Working},
            {To: Idle},                                               // the last branch has no guard: a choice is total
        }},
        {ID: LiveH, Parent: Live, Type: fsm.DeepHistory, Default: Idle}, // Default: used when Live has no record yet
        {ID: BetweenH, Parent: Between, Type: fsm.ShallowHistory},    // no Default: Between's initial child
        {ID: Held, Parent: Activity},                                 // a sibling of Live, so moving here exits Live
        {ID: Paused, Parent: Live, Unused: true},                     // still being written: exempt from the reachability check
        // ...
    },
    Transitions: []transition{
        {From: Idle, On: KindTell, To: Working, Do: []action{deliver}},      // external
        {From: Working, On: KindTell, Type: fsm.Internal, Do: []action{steer}}, // internal self
        {From: Stalled, On: KindNudge, Type: fsm.Reenter, Do: []action{countNudge}}, // external self
        {From: Between, On: KindAttach, When: hasConversation, To: Attached},
        {From: Live, On: KindCrashed, To: Crashed},                   // bubbles from every Live descendant
        {From: Exited, On: KindTell, Type: fsm.Ignore},               // handled: no transition, no error
        {From: Working, On: KindAttach, To: Attaching,
            Emit: []Effect{StopConversation{Force: false}}},          // a static effect, for the owner to run
        {From: Stopping, On: KindStopped, To: Attached},              // the owner reports the outcome as an event
        {From: Stopping, On: KindStopFailed, To: Crashed},
        {From: Held, On: KindLimitReset, To: LiveH},                  // back to exactly where it was
        // ...
    },
})                                       // validates; see Validation

// Instances
m := def.New(ctx0)                       // enters the initial configuration
m, err := def.Restore(ctx0, snap)       // a Snapshot[State]; no entry actions
m.Snapshot()                             // the configuration and history records
m.OnCommit(func(ctx context.Context, from, to *Snapshot[State], ev Event) error { ... })

res, err := m.Fire(ctx, ev)              // runs to completion
for _, f := range res.Effects { ... }    // the owner runs them, in order, and fires their outcomes
m.Is(Busy)                               // true if Busy or any descendant is active
m.Configuration()                        // the active leaves, in region order
m.Context()                              // the Ctx
m.Can(ev)                                // whether ev would be handled, guards included

// A View is a read-only look at the configuration, for guards and actions
// that depend on another region.
type View[State comparable] interface {
    Is(s State) bool
    Configuration() []State
}

// Guards get the context, the event and a View
type Guard[State comparable, Event, Ctx any] func(c Ctx, ev Event, in View[State]) bool

// Actions get the context, the event, and an Out: a View that can also raise
// events and emit effects. out.Raise(ev) queues an event for this machine;
// out.Emit(f) adds an effect to the result.
type Action[State comparable, Event, Ctx, Effect any] func(ctx context.Context, c Ctx, ev Event, out Out[State, Event, Effect])

def.Mermaid()                            // a state diagram of the definition
def.Describe()                           // a text listing of every state and transition
```

At the call site, aliases keep the type parameters out of view. Guards and actions need only three or four of them:

```go
type (
    spec       = fsm.Spec[AgentState, EventKind, AgentEvent, *agentContext, AgentEffect]
    state      = fsm.StateSpec[AgentState, AgentEvent, *agentContext, AgentEffect]
    transition = fsm.TransitionSpec[AgentState, EventKind, AgentEvent, *agentContext, AgentEffect]
    branch     = fsm.BranchSpec[AgentState, AgentEvent, *agentContext]
    guard      = fsm.Guard[AgentState, AgentEvent, *agentContext]
    action     = fsm.Action[AgentState, AgentEvent, *agentContext, AgentEffect]
    machine    = fsm.Machine[AgentState, EventKind, AgentEvent, *agentContext, AgentEffect]
)
```

**Reading an event's fields.** Events are usually a sum type (an interface), so a guard on one kind has to assert the event's type. A small generic helper in the caller's package narrows a guard to one event type: `on(func(c *agentContext, ev TurnEnded, in view) bool { ... })`, with any other event failing the guard. The library can't export it with type inference, because Go can't infer the context and event types from the result, so the docs show the pattern instead.

## Semantics

### Choosing transitions

For an event `ev` in configuration `cfg`:

1. **One candidate per active leaf.** Walk from the leaf up through its ancestors. The first state with transitions for `ev.Kind()` supplies the candidates. A state's own transitions override its ancestors': the inner state wins.
2. **Guards.** Of that state's transitions for the kind, keep those whose guard passes (no guard means it always passes).
   - More than one passing is `ErrAmbiguous`. Guards on one state and kind must be mutually exclusive. There is no first-wins, so the order of declaration never changes behaviour.
   - A transition with `Else: true` is taken only if no guarded transition passes. There can be at most one.
   - If nothing passes and there's no `Else`, the search goes on up the ancestors.
3. **Regions.** Each region contributes at most one transition. Transitions on the same source, reached from several leaves, are counted once.
4. **Conflicts.** Two chosen transitions conflict when their exit sets overlap.
   - If one's source is a descendant of the other's, the descendant's transition wins. This is the inner-wins rule again.
   - Otherwise it's `ErrConflict`. SCXML resolves this by document order; we report it, because a conflict between unrelated regions is a modelling mistake.
5. **Unhandled.** If no transition is chosen and no state on the paths has an `Ignore` transition for the kind, `Fire` returns `ErrUnhandled`, with the configuration unchanged. `Ignore` marks an event as deliberately dropped, so a dropped event is never confused with one the machine missed.

Guards must have no side effects, and they get no `context.Context` because they must not do I/O. A guard that depends on another region reads it through its `View`, which shows the configuration as it was before the microstep, the same for every guard in it. Anything a guard needs from outside, such as a ticket's status or open asks, goes into the event's payload or into the context before `Fire`. That keeps a guard a pure function, so it can be tested with a table.

### Executing a microstep

The chosen transitions run as one microstep, in this order:

1. **Resolve the target configuration.** Entering a composite enters its initial child, entering a parallel state enters every region, a choice is resolved by its branches (see Choices; a choice can lead to another choice), and a history state is replaced by its record (see History). This also works out the new history records: every composite or parallel state the microstep exits records what it had active. All of this happens before anything runs, so the commit sees the final target.
2. **Commit.** `OnCommit(from, to, ev)` runs once per microstep, with the whole before and after snapshots: configurations and history records. If it returns an error, `Fire` returns `ErrCommit` wrapping it: no action has run, and the configuration is unchanged. An internal transition doesn't change the configuration, so it doesn't call the commit.
3. **Exit actions,** innermost first. Across regions they run in region declaration order, so the order is always the same.
4. **Transition actions,** in the order the transitions were chosen (region order).
5. **The configuration becomes the target.**
6. **Entry actions,** outermost first, in region order.
7. **Effects.** A transition's static effects (`Emit`), and those its actions emitted through `out.Emit`, are appended to the result in the order they were produced: the microstep's transitions in region order, then exit, transition and entry actions in the order above.
8. **Raised events.** Events raised by any action join the machine's internal queue. `Fire` then handles each in turn as its own microstep, until the queue is empty. Raised events go before anything else the owner fires later.

During exit and transition actions, an action's `out` shows the old configuration; during entry actions it shows the new one.

**Bounded chains.** A run of raised events longer than a configurable limit (default 64) ends with `ErrLivelock`. The configuration stays as the last completed microstep left it.

### Actions and effects

There are two ways for a transition to cause work, and they're used for different things:

| | Actions (callbacks) | Effects (requests) |
|---|---|---|
| Runs | inside `Fire`, synchronously | after `Fire` returns, by the owner |
| For | changing the context in memory: counters, declarations, timestamps | anything with I/O or that can be slow or fail: stopping a conversation, git, sending a message, starting a timer |
| Outcome | none; an action can't fail (below) | reported back by the owner as an event, e.g. `KindStopped` or `KindStopFailed` |
| Testing | assert on the context | assert on `res.Effects` as plain values, with no fakes needed |

- **Order.** `Fire` returns every effect produced during its run-to-completion, across all its microsteps, in the order they were produced. The owner runs them in that order, or starts them in that order if it runs them concurrently. go-fsm doesn't care which.
- **The commit comes first.** Effects are returned only for microsteps that committed. An aborted microstep (`ErrCommit`) returns none, so no external work starts for a transition that was never recorded.
- **An error part-way** (`ErrLivelock`, `ErrAmbiguous` on a raised event) returns the effects of the microsteps that did commit, alongside the error. Those transitions happened, so their work must still run.
- **No effects inside the machine.** An action never runs I/O itself: it emits an effect. That's what keeps `Fire` fast and the machine testable, and for slop-bot it keeps slow work off the agent's loop (CONC-4).

**Actions don't return errors.** Once the commit has succeeded, the transition has happened, so an action failing is a new fact, not a reason to undo it. Anything that can fail belongs in an effect, whose outcome comes back as an event (`KindStopFailed`, say), which the machine handles like any other. That keeps the recorded state truthful and puts failure handling in the definition, where it can be seen. A panic in an action is a programming error: it isn't recovered.


### Choices

A choice is shorthand for guarded transitions: the transition's own guard decides whether it fires, and the choice's branches then decide where it lands.

- **Branches are tried in order,** and the first whose guard passes wins. A choice is declared in one place, as one list, and most choices are priority lists ("an open ask, else a failed turn, else blockers, else a nudge"), so this reads like `if / else if / else`. `Mermaid()` numbers the branches, so the diagram shows the order. This is the one exception to exclusive guards: ordinary transitions are spread across states and levels, so making their order matter would be a trap.
- **A choice is total.** Its last branch has no guard, so a transition that reaches it always lands somewhere.
- **Its guards run before any action.** They see the context and the event as they were before the microstep, not changes made by the transition's own actions, because the target must be known before the commit. In UML terms that makes it a *junction*: UML's *choice* is evaluated after the transition's actions. A decision that depends on what an action did is made by the action raising an event, and the next microstep deciding.

### Self-transitions

| Declared as | Exit and entry | Commit | Use |
|---|---|---|---|
| `Type: fsm.Internal` | No | No | Change the context without changing state, e.g. steer a running turn |
| `Type: fsm.Reenter` | Yes, for the state and its active descendants | Yes, with an unchanged configuration | Restart a state, e.g. reset a stall timer |

### History

A history state is a pseudo-state, a child of the composite or parallel state it remembers (its *parent*). It has no actions and no transitions of its own; transitions only target it.

- **Recording.** Whenever a microstep exits the parent, the parent's record is set to what it had active at that moment:
  - **deep history** records every active leaf below the parent, through nested composites and parallel regions
  - **shallow history** records only the parent's active child, or for a parallel parent, each region's active child

  The record is replaced on each exit; there is one record per parent, not a stack. A re-entering self-transition (`Reenter`) on the parent, or on an ancestor of it, counts as an exit and records too.
- **Entering.** A transition targeting a history state enters the recorded states, as an ordinary entry, outermost first with every entry action. Under shallow history, each recorded child that's a composite then enters its own initial child. If the parent has no record yet, the history state's `Default` is used; without one, it's the parent's own initial entry.
- **Within a single microstep,** history is resolved against the records as they were before it started, so a transition that both exits and re-enters a parent through its history goes back to where it was.
- **Choices are never recorded,** because they're transient. A recorded state always exists in the definition, since definitions are immutable.
- **Persistence.** The records are part of the machine's snapshot. The commit hook sees them change, and `Restore` takes them back, so a machine resumed after a restart still remembers where each composite was. A caller that doesn't need that across restarts can store only the configuration, and restored history is then empty, which falls back to the defaults.

**The interrupting state must be outside the parent.** A record is written only when its parent is exited, so a state that interrupts the parent's children can't be their sibling: moving to a sibling doesn't exit the parent. For an agent held at its usage limit, `Held` sits beside `Live`, which holds the history state, as `Activity{Live{..., LiveH}, Held}`.

Use history for "resume exactly where it was" after an interruption, such as an agent held at its plan's usage limit going back to the waiting state it left. Use a choice for "go to where it should be now", when facts may have changed during the interruption.

### Restore

`def.Restore(c, snap)` builds a machine from a snapshot without running any entry action and without calling the commit hook. It fills in ancestors from the active leaves, and each leaf must be in a different region. It rejects:

- a leaf that's unknown or isn't a leaf
- two leaves in the same region
- a configuration that leaves a region with no active leaf
- a choice or history state among the active states
- a history record for a state with no history state, or one naming states outside its parent, or (for a deep record) a set of leaves that isn't a legal configuration of the parent

This is how slop-bot resumes an agent from `state.db`, so it must never quietly fix a stored snapshot that's invalid.

### Concurrency

A Machine isn't safe for concurrent use. Its owner, slop-bot's per-agent actor, is the only goroutine that calls it. An action calling `Fire` on its own machine gets `ErrReentrant`; it should use `out.Raise`. A Definition is immutable and may be shared.

## Validation

`Define` returns every problem it finds, joined into one error, not just the first.

It rejects:
- a parent or target that doesn't exist, or a cycle of parents
- a state other than the `Root` with no parent, or a state whose ID is the zero value of the state type (a zero `Parent` means none, so the zero value can't name a state: start an `iota` enum at 1)
- a field that doesn't apply to the state's or transition's type, such as an `Initial` on a leaf, `Branches` on a composite, or a `To` on an internal transition. The struct has every type's fields, so these compile, and `Define` names each one
- a composite with no initial child, or an initial state that isn't its child
- a parallel state with fewer than two regions, or a region that isn't a composite
- a choice whose last branch has a guard, a branch other than the last without one, or a choice with transitions of its own
- a state and event kind with two transitions that both have no guard, or with more than one `Else`
- an `Ignore` transition alongside transitions for the same state and kind
- a history state whose parent isn't a composite or parallel state, more than one history state of each kind per parent, a history state with transitions of its own, or a `Default` outside its parent
- a state that can't be reached from the initial configuration, unless it's marked `Unused`
- a state marked `Unused` that *is* reachable from the initial configuration, so the marker is removed once the state is wired in. It's the same idea as a linter's report of an unused suppression.

**Unused states.** `Unused` is for a definition that's still being written: a state that's declared, perhaps with its own transitions, but that nothing leads to yet. The reachability check starts from the initial configuration and from every unused state, so the states that are reachable only through an unused one are exempt too, and don't need marking themselves. Marking a composite or parallel state also covers its descendants. Everything else is still checked on unused states, so their transitions must be valid. `Mermaid()` draws them dashed.

Exclusive guards can't be checked statically. `ErrAmbiguous` catches them when they fire, and the test helpers catch them in tests (below).

## Introspection and observability

- **`Configuration`, `Is` and `Can`:** for callers and tests.
- **`def.Mermaid()`:** draws the definition as a state diagram, with regions as parallel blocks, guards as edge labels, and choice branches numbered in order. slop-bot's docs can embed the agent machine and regenerate it, with a golden test so the diagram can't drift from the code.
- **`def.Describe()`:** a text listing of the definition: the state tree, indented, with each state's transitions under it. It's the reading view of the hierarchy for anyone without a diagram renderer, agents included, and it gets a golden test too.
- **An `Observer` hook:** called with each microstep (its transitions, from, to and event) and with each ignored or unhandled event. The caller supplies the logger, as the repo's rule is to inject loggers. go-fsm doesn't log.

## Errors

These are sentinel errors, for checking with `errors.Is`. They wrap details: the state, the event kind, and the transitions involved.

| Error | When |
|---|---|
| `ErrUnhandled` | No transition and no `Ignore` for the event |
| `ErrAmbiguous` | More than one guard passed on one state and kind |
| `ErrConflict` | Two regions chose transitions with overlapping exits |
| `ErrCommit` | The commit hook failed; nothing ran |
| `ErrLivelock` | Raised events went past the chain limit |
| `ErrReentrant` | `Fire` was called from inside an action |
| `ErrInvalidSnapshot` | `Restore` was given an impossible configuration or history record |

## Testing

- **Unit tests:** one table test per semantic rule: bubbling, inner-wins, ambiguity, else, region dedup, conflict, commit-abort, the order of exit, transition and entry actions, internal against external self-transitions, choice resolution, the raised-event queue and its limit, restore, and validation.
  - **Effects:** static and dynamic effects in production order across microsteps, none for an aborted commit, and those of committed microsteps returned alongside a later error.
  - **History:** deep and shallow recording, through nested composites and parallel regions; the default when there's no record; re-entry running every entry action; `Reenter` on the parent recording; a microstep that exits and re-enters through history; and a snapshot round trip through `Restore`. Every rule is negative-tested: break the rule in the code and its test must fail.
- **Fuzzing:** random sequences of events against several fixed sample machines, checking invariants after every `Fire`:
  - the configuration is legal
  - the commit hook ran exactly once for each microstep that changed the configuration, and never when one aborted
  - entry and exit actions balance for every state
  - `Is` agrees with `Configuration`
  - every history record is a legal configuration of its parent, and entering through it yields exactly the recorded states
- **A test helper,** `fsmtest.Exhaust(def, events)`, that fires every event kind in every reachable configuration. It reports `ErrAmbiguous`, `ErrConflict` and `ErrUnhandled` cases, so a definition's guards and coverage are checked in its owner's own tests.
- **Golden tests** for `Mermaid()` and `Describe()`. The golden files are generated, so their directory gets a `.gitattributes` with `linguist-generated=true`.
- **Tooling:** testify only, and nothing beyond the standard library at runtime.

## How slop-bot's agents would use it

This is an outline; the mapping is worked out when slop-bot adopts go-fsm. It follows the WP3 inventory and `phase.go`.

```mermaid
stateDiagram-v2
    state Agent {
        state Activity {
            [*] --> Starting
            Starting --> Busy
            state Busy {
                Refining
                Working
            }
            state Between {
                Idle
                WaitingUser
                Discussion
                WaitingMerge
                Stalled
            }
            Busy --> Between : turn ended
            Between --> Busy : tell / ticket sync
            Between --> Attached : attach
            Busy --> Attached : attach
            Attached --> AfterAttach : hand back
            state AfterAttach <<choice>>
            AfterAttach --> Between
            AfterAttach --> Busy
            state Dead {
                Exited
                Crashed
            }
            Dead --> Idle : resume
            state Ended {
                Released
                Done
            }
        }
        --
        state Lifecycle {
            [*] --> LifeLive
            LifeLive --> Attaching
            LifeLive --> Parking
            LifeLive --> Finishing
            LifeLive --> Draining
            Draining --> Ending
        }
        --
        state Turn {
            [*] --> TurnNone
            TurnNone --> Turning
            Turning --> Settling
            Settling --> TurnNone
        }
    }
```

- **Only Activity is stored.** The commit hook writes `state.db` when Activity's leaf changes, and skips it when only Lifecycle or Turn moved. A failed write aborts the microstep. The actor marks the record dirty and retries, as WP3 (d) does today.
- **Restore** takes the stored Activity leaf, with `LifeLive` and `TurnNone`, and the stored history records if Activity has a history state.
- **History:** a deep history state on Activity would let a future `Held` state (the plan's usage limit) resume exactly where the agent was. The return from an abandoned attach stays a choice, because the agent's asks and declarations may have changed while a person was attached.
- **Guards across regions,** such as "parkable only with no turn, while live, and between turns", read the guard's `View`. That takes the place of today's `active()`, which combines five flags.
- **Lifecycle overrides:** "draining from anywhere but ending" is a single transition on the Lifecycle region's live states, not one per state.
- **The event kinds** are WP3 (d)'s `agentEvent` sum type, one kind per trigger in the inventory. The harness events, timers, API calls and ticket syncs all already arrive through one mailbox.
- **External reads** (a ticket's status, open asks, blockers, the nudge count) are loaded into the event or the context by the actor before `Fire`. Guards stay pure.
- **Effects** are WP3 (d)'s slow work: stopping or interrupting a conversation, creating worktrees, a TUI send, a delivery. The actor runs them off its loop and posts their outcomes back to its mailbox as events.

## Project setup

- **Code:** one package, `fsm`, plus `fsmtest` for the helpers. Go 1.27, generics throughout.
- **`test.sh`:** gofmt, `go vet`, staticcheck, and `go test -race` with fuzz seeds. It's the same command locally and in CI.
- **CI:** a small GitHub Actions workflow running `test.sh`, with actions pinned by SHA as in slop-factory.
- **Releases:** semver tags. slop-bot requires a tagged version, so it doesn't need a `replace`.

## Decisions

These were open questions in the first draft. The user's answers, 2026-11-29:

1. **Actions don't return errors.** Failures come back as events, and nothing is rolled back. The machine itself stays synchronous: `Fire` does all its work before it returns. What makes the whole system asynchronous is that slow or failing work is an effect, run by the owner, with its outcome reported back later as an event.
2. **Conflicts between regions are errors** (`ErrConflict`), not settled by declaration order.
3. **Guards are pure:** no I/O and no `context.Context`. Outside data is loaded into the event or the context before `Fire`.
4. **Choice states are in v1.** A choice is shorthand for guarded transitions: the transition's own guard decides whether it fires, and the choice's guards then decide where it lands. A choice must be total, so a transition that reaches one always lands somewhere.
5. **History records are part of the snapshot,** so they survive a restart when the caller stores them.
6. **An unreachable state fails the build,** unless it's marked `Unused`. Unfinished states can then sit in a definition while it's being written (see Validation).
7. **Five type parameters,** hidden behind aliases at the call site.
8. **Durable effects are left for later** (see Non-goals).

From the API prototypes (`prototypes/`), 2026-11-29:

9. **A definition is data,** a `Spec` of struct literals, not a fluent or nested builder. Each row stands alone, which suits searching and editing, by people and agents alike, and suits large machines. The hierarchy is read from `Mermaid()` and `Describe()`. A nested builder may be added later as a front end that produces a `Spec`.
10. **A choice's branches are tried in order,** first match wins. Ordinary transitions keep exclusive guards.
11. **Guards and actions get a read-only `View` of the configuration,** instead of reaching the machine through the context. Nothing has to be wired up after `New` or `Restore`, a guard can't fire the machine, and what it sees is exact: the configuration before the microstep.
12. **Type parameters have descriptive names** (`State`, `Kind`, `Event`, `Ctx`, `Effect`) in declarations, as godoc shows them. Method receivers may use short names.
