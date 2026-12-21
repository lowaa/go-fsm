# go-statechart design

**Status:** agreed and implemented, 2026-11-29. Every question is answered (see Decisions). The engine is package `statechart` at the module root; `examples/` has three worked examples.
**Module:** `github.com/lowaa/go-statechart`
**First user:** slop-bot's agents, after WP3 of the slop-bot tech-debt plan. Its inventory of the agent's states supplies the requirements this design is checked against.

## Goals

go-statechart is a statechart library for Go: typed, deterministic, and easy to test. A machine's whole behaviour is in one definition, which can be read, validated and drawn.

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
- **Saving before anything is seen:** a commit hook saves each move, with the context the actions produced, before the move takes effect. The actions run on a copy of the context, and nothing they produce leaves the machine until the commit succeeds. If it fails, the copy is thrown away: the state and the context are unchanged, and no effect has been returned.

## Non-goals (v1)

These are left out to keep v1 small. Where the design leaves room for one, that's noted.

- **SCXML compliance, or loading machines from XML or JSON.** Machines are Go code.
- **Timers and delayed events.** The caller owns time and fires its own events. An action that wants a timer emits an effect asking for one, and the owner fires the event when it's due.
- **Goroutines, locking or async actions.** A machine is driven by one goroutine, its owner's.
- **Storing state.** The commit hook is the caller's code; go-statechart stores nothing.
- **Generated code.**
- **Durable effects.** Every effect of a microstep, static or dynamic, is known when the commit runs. A later version could therefore give the commit hook the effects, to store with the state change (an outbox), and they'd still run after a crash. That would give at-least-once delivery, so those effects would have to be idempotent. The design leaves room for this: the hook gets a `Commit` struct, which can gain the effects without a signature change.

## Concepts

| Term | Meaning |
|---|---|
| **Definition** | The machine's states, transitions, guards and actions. It's built once, validated, then immutable and safe to share. |
| **Machine** | One instance of a definition: its configuration, its history records and its context. During `Fire` it also holds the queue of raised events, which is always empty when `Fire` returns. |
| **State** | It is one of five kinds: a *leaf*; a *composite*, with children and exactly one active; a *parallel* state, whose children (regions) are all active at once; a *choice*, a transient pseudo-state resolved by guards the moment it's entered; or a *history* pseudo-state, which re-enters what its parent last had active. |
| **History record** | What a composite state had active inside it when it was last exited, kept per machine instance for its history state. |
| **Snapshot** | A configuration plus its history records: everything `Restore` needs to rebuild a machine. |
| **Region** | A child of a parallel state. Each region is a composite with its own initial state. The regions are all active at once and each has its own active state, so an agent can be `Working` in its activity region, `Draining` in its lifecycle region and `Turning` in its turn region, all at the same time. Without regions, every combination would need a state of its own. |
| **Configuration** | The active leaves: one per active region. Every ancestor of an active leaf is active too, so the leaves are enough to say which states are. |
| **Event** | A value carrying a *kind*, which transitions match on, and a payload that guards and actions read. |
| **Context** | The instance's data, of type `Ctx`. Guards read it, and actions change a copy of it, which becomes the current context when the microstep commits. |
| **Effect** | A value of type `Effect` that a transition or action emits for the owner to run, e.g. `StopConversation{Force: false}`. The machine never runs effects itself. |
| **Microstep** | Handling one event: choose the transitions, run the exit, transition and entry actions on a copy of the context, commit, then let the move take effect. |
| **Run-to-completion** | `Fire` handles its event, then every event the actions raised, before it returns. |

## API sketch

The sketch shows the API's shape; the package's own doc comments are the reference.

A definition is data: a `Spec` of states and transitions, written as struct literals. Each row stands alone, so a search for an event kind or a state finds every row that involves it, with its source and target, and a row is added or changed without regard to where it sits. People see the hierarchy in the diagram `Mermaid()` draws, and in the text listing `Describe()` prints (see Introspection). A nested builder could be added later, as a front end that produces the same `Spec`.

```go
// An event knows its kind; transitions match on the kind.
type HasKind[Kind comparable] interface{ Kind() Kind }

// The type parameters are the caller's types for states, event kinds, events,
// the context and effects. Ctx is a pointer type (see Validation) with a deep
// Clone: actions change a clone, which becomes current when the commit succeeds.
type Cloner[T any] interface{ Clone() T }

type Definition[State, Kind comparable, Event HasKind[Kind], Ctx Cloner[Ctx], Effect any] struct{ /* unexported */ }

func Define[State, Kind comparable, Event HasKind[Kind], Ctx Cloner[Ctx], Effect any](
    spec *Spec[State, Kind, Event, Ctx, Effect]) (*Definition[State, Kind, Event, Ctx, Effect], error)

type Spec[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any] struct {
    Root        State
    States      []StateSpec[State, Event, Ctx, Effect]
    Transitions []TransitionSpec[State, Kind, Event, Ctx, Effect]
}
// StateSpec: ID, Parent, Type, Initial, Default, Branches, Entry, Exit, Unused.
// TransitionSpec: Name, From, On, When, Else, Type, To, Do, Emit.
// BranchSpec: Name, When, To, Do, Emit.

def, err := statechart.Define(&spec{
    Root: Agent,
    States: []state{
        {ID: Agent, Type: statechart.Parallel},                              // its children are regions
        {ID: Activity, Parent: Agent, Type: statechart.Composite, Initial: Running},
        {ID: Running, Parent: Activity, Type: statechart.Composite, Initial: Busy},
        {ID: Busy, Parent: Running, Type: statechart.Composite, Initial: Working},
        {ID: Working, Parent: Busy,
            Entry: []action{markTurnStart}, Exit: []action{recordTurnTime}},
        {ID: AfterAttach, Parent: Running, Type: statechart.Choice, Branches: []branch{
            {When: hasOpenAsk, To: WaitingUser},                      // tried in order: the first that passes wins
            {When: isWorkingTicket, To: Working},
            {To: Idle},                                               // the last branch has no guard: a choice is total
        }},
        {ID: RunningH, Parent: Running, Type: statechart.DeepHistory, Default: Idle}, // Default: used when Running has no record yet
        {ID: BetweenH, Parent: Between, Type: statechart.ShallowHistory},    // no Default: Between's initial child
        {ID: Held, Parent: Activity},                                 // a sibling of Running, so moving here exits Running
        {ID: Paused, Parent: Running, Unused: true},                     // still being written: exempt from the reachability check
        // ...
    },
    Transitions: []transition{
        {From: Idle, On: KindTell, To: Working, Do: []action{deliver}},      // external
        {From: Working, On: KindTell, Type: statechart.Internal, Do: []action{steer}}, // internal self
        {From: Stalled, On: KindNudge, Type: statechart.Reenter, Do: []action{countNudge}}, // external self
        {From: Between, On: KindAttach, When: hasConversation, To: Attached},
        {From: Running, On: KindCrashed, To: Crashed},                   // bubbles from every Running descendant
        {From: Exited, On: KindTell, Type: statechart.Ignore},               // handled: no transition, no error
        {From: Working, On: KindAttach, To: Stopping,
            Emit: []Effect{StopConversation{Force: false}}},          // a static effect, for the owner to run
        {From: Stopping, On: KindStopped, To: Attached},              // the owner reports the outcome as an event
        {From: Stopping, On: KindStopFailed, To: Crashed},
        {From: Held, On: KindLimitReset, To: RunningH},                  // back to exactly where it was
        // ...
    },
})                                       // validates; see Validation

// Instances
m := def.New(ctx0, opts)                 // not started yet, so the hooks can be attached first
m.OnCommit(func(ctx context.Context, c *Commit[State, Event, Ctx]) error { ... })
res, err := m.Start(ctx, Spawned{})      // enters the initial configuration: see Starting
restored, err := def.Restore(ctx0, snap, opts) // started from a Snapshot[State]; no entry actions, no commit
m.Snapshot()                             // the configuration and history records

res, err := m.Fire(ctx, ev)              // runs to completion; res is never nil
for _, f := range res.Effects { ... }    // the owner runs them, in order, and fires their outcomes
res.Unprocessed                          // after an error part-way: the events not handled, in order
m.Is(Busy)                               // true if Busy or any descendant is active
m.Configuration()                        // the active leaves, in document order
m.Context()                              // the current Ctx: call it each time, as each commit replaces it
m.Can(ev)                                // whether ev would be handled, guards included

type Options[State comparable, Event any] struct {
    MaxChain int                         // raised events per Fire; default 64
    Observer Observer[State, Event]      // told of each microstep, and of ignored and unhandled events; statechart.Observers tees several
}

// A View is a read-only look at the configuration, for guards and actions
// that depend on another region.
type View[State comparable] interface {
    Is(s State) bool
    Configuration() []State
}

// Out is an action's View, which can also raise events for this machine and
// emit effects into the result.
type Out[State comparable, Event, Effect any] interface {
    View[State]
    Raise(ev Event)
    Emit(f Effect)
    Note(s string)                       // a detail for this microstep's Commit.Notes
    Exited(s State) bool                 // whether this microstep exits s itself
}

// Guards and actions are named, so the diagram, the listing and the observer
// can show them: Go has no usable name for a closure. A zero Guard means none.
type Guard[State comparable, Event, Ctx any] struct {
    Name string
    Fn   func(c Ctx, ev Event, in View[State]) bool
}
type Action[State comparable, Event, Ctx, Effect any] struct {
    Name string
    Fn   func(ctx context.Context, c Ctx, ev Event, out Out[State, Event, Effect])
}

type Result[Event, Effect any] struct {
    Effects     []Effect
    Unprocessed []Event
}

// Commit is what the commit hook saves: the move, and the context before and
// after the microstep's actions. The move is the hook's own copy, to keep or
// change. The contexts aren't: the hook reads them and leaves them alone, as
// After becomes the live context.
type Commit[State comparable, Event, Ctx any] struct {
    Microstep[State, Event]              // the move, as the observer is told it
    Before, After Ctx
}

// Microstep is one microstep's move: what the commit hook saves, and what the
// observer is told once it has committed. Each gets a copy of its own.
type Microstep[State comparable, Event any] struct {
    Event    Event
    Start    bool                        // Start's initial microstep, whose From is empty
    From, To *Snapshot[State]
    Taken    []Taken[State]              // the transitions, in the order they ran; none for Start's
    Notes    []Note[State]               // what the actions noted, in the order they ran
}

// Note is one detail an action added with Out.Note, with where it came from.
type Note[State comparable] struct {
    Text       string
    Region     State                     // the innermost region holding the action's state or transition's source; zero outside any parallel state
    Transition string                    // the transition whose action (or branch's) added it; empty for an entry or exit action
    Taken      int                       // that transition's index in Taken; -1 for an entry or exit action
}

// An Observer is told of each microstep that committed, and of each event
// that was ignored or unhandled. statechart.Observers(a, b) tells several.
type Observer[State comparable, Event any] interface {
    Microstep(m *Microstep[State, Event])
    Dropped(d *Drop[State, Event])
}
type Drop[State comparable, Event any] struct {
    Event     Event
    Unhandled bool                       // false: a transition ignored it on purpose
    In        *Snapshot[State]           // where it was dropped
}

// Taken is one transition of a microstep.
type Taken[State comparable] struct {
    Name     string
    Region   State                       // the innermost region holding From; zero outside any parallel state
    From, To State                       // To is after choices, a history state as it is (where it landed is in Microstep.To); zero for an internal transition
    Branches []string                    // the names of the choice branches it took, in order
}

def.Mermaid()                            // a state diagram of the definition, ignores left out
def.Mermaid(statechart.ShowIgnores())           // with them
def.Describe()                           // a text listing of every state and transition
```

At the call site, aliases keep the type parameters out of view. Guards and actions need only three or four of them:

```go
type (
    spec       = statechart.Spec[AgentState, EventKind, AgentEvent, *agentContext, AgentEffect]
    state      = statechart.StateSpec[AgentState, AgentEvent, *agentContext, AgentEffect]
    transition = statechart.TransitionSpec[AgentState, EventKind, AgentEvent, *agentContext, AgentEffect]
    branch     = statechart.BranchSpec[AgentState, AgentEvent, *agentContext, AgentEffect]
    guard      = statechart.Guard[AgentState, AgentEvent, *agentContext]
    action     = statechart.Action[AgentState, AgentEvent, *agentContext, AgentEffect]
    machine    = statechart.Machine[AgentState, EventKind, AgentEvent, *agentContext, AgentEffect]
    view       = statechart.View[AgentState]
)

var hasOpenAsk = guard{Name: "has an open ask", Fn: func(c *agentContext, _ AgentEvent, _ view) bool {
    return c.OpenAsks > 0
}}
```

**Reading an event's fields.** Events are usually a sum type (an interface), so a guard on one kind has to assert the event's type. A small generic helper in the caller's package narrows a guard to one event type: `on("clean exit", func(c *agentContext, ev Exited, in view) bool { ... })`, with any other event failing the guard. The library can't export it with type inference, because Go can't infer the context and event types from the result, so the docs show the pattern instead.

### Starting

`def.New` makes a machine that hasn't entered anything yet, so the commit hook can be attached before the first commit. `m.Start(ctx, ev)` then enters the initial configuration as a microstep of its own:
- entry actions run on a copy of the context, with `ev`, the owner's event for the start, such as `Spawned{}`
- the commit sees `From` as an empty snapshot
- their effects and raised events come back in the result, as from `Fire`

`ev` is only for the entry actions: it's never matched against transitions, and the engine never calls its `Kind`. It may be the zero `Event`, a nil interface included, when the entry actions don't need one, so no kind has to be kept for it. The entry actions are still given it, so an action that reads the event must expect the zero one at Start; a kind kept for it, such as `KindStart`, reads best in logs. `chartslog` logs a nil one, interface or pointer, as `none`. If the initial commit fails, nothing has started: `Start` returns `ErrCommit`, and may be called again. Once that commit succeeds, the machine has started, even if a raised event then fails, which comes back in `res.Unprocessed` as from `Fire`. `Fire` before `Start` returns `ErrNotStarted`, and `Start` on a started machine returns `ErrStarted`. After `Start`'s own errors (`ErrCommit` on the initial commit, `ErrStarted`, `ErrReentrant`), `res.Unprocessed` is empty, as `ev` isn't an event to fire. `Restore` returns a machine that has already started.

## Semantics

### Choosing transitions

For an event `ev` in configuration `cfg`:

1. **One candidate per active leaf.** Walk from the leaf up through its ancestors. The first state with transitions for `ev.Kind()`, `Ignore` ones included, whose guards let one through, supplies the leaf's candidate. A state's own transitions override its ancestors': the inner state wins.
2. **Guards.** Of that state's transitions for the kind, keep those whose guard passes (no guard means it always passes).
   - More than one passing is `ErrAmbiguous`. Guards on one state and kind must be mutually exclusive. There is no first-wins, so the order of declaration never changes behaviour.
   - A transition with `Else: true` is taken only if no guarded transition passes. There can be at most one, and it has no guard of its own.
   - If nothing passes and there's no `Else`, the search goes on up the ancestors.
   - **An `Ignore` that passes is the leaf's candidate.** It handles the event for that leaf, so the search stops there: nothing above it sees the event from that leaf. An `Ignore` may have a guard, which makes it a guarded drop, but no target, actions or effects. So `{From: Attached, On: KindExited, Type: Ignore}` keeps an attached agent attached, although `Running` above it handles `KindExited`. An `Ignore` can also be the `Else` of guarded transitions ("if g, go to Y; otherwise drop it"). It only decides for its own leaf, though: another region's transition chosen in the same microstep can still exit the state, and an `Ignore` or internal transition exits nothing, so it doesn't conflict with one that does. (An internal transition on a state that's exited that way still runs its action, after the exit actions, as in SCXML.)
3. **Dedup.** Every leaf contributes at most one candidate. A transition reached from several leaves, as on a parallel state's ancestor, is counted once. A region with a parallel state nested inside it has several leaves, and each may contribute; rule 4 sorts out what they share.

   **A fallback above a parallel state runs beside a region's own transition.** Each region's leaf searches for itself, so a transition declared on an ancestor of a parallel state, meant as "if nothing else handles it", is the candidate of every region that doesn't handle the event. When both exit something, their exit sets overlap and rule 4 drops the outer one. When either is internal and exits nothing, nothing conflicts, and both run in one microstep: in the rollout example, Root refused an `Approve` that the Approval region accepted. Either declare the fallback only on the states where it applies, such as the root's other children, or give each region that doesn't own the event an `Ignore`, which stops its search there. `charttest.Exhaust` reports every microstep where the fallback runs beside a region's own transition (Testing). It can't report one that runs beside a region's `Ignore`: that is the pattern just described, the fallback answering while the other regions drop the event. So a region that means to drop an event the fallback still answers, for its leaf's sake, is for the owner's own tests to check.
4. **Conflicts.** Two chosen transitions conflict when their exit sets overlap (see Transition domains). `Ignore` and internal transitions exit nothing, so they never conflict.
   - If one's source is a descendant of the other's, the descendant's transition wins. This is the inner-wins rule again.
   - Otherwise it's `ErrConflict`. SCXML resolves this by document order; we report it, because a conflict between unrelated regions is a modelling mistake.
5. **Unhandled.** If no leaf found a candidate, `Fire` returns `ErrUnhandled`, with the configuration unchanged. An event that's deliberately dropped is declared with `Ignore`, so it's never confused with one the machine missed.

Guards must have no side effects, and they get no `context.Context` because they must not do I/O. A guard that depends on another region reads it through its `View`, which shows the configuration as it was before the microstep, the same for every guard in it. Anything a guard needs from outside, such as a ticket's status or open asks, goes into the event's payload or into the context before `Fire`. That keeps a guard a pure function, so it can be tested with a table.

### Transition domains

What a transition exits and enters follows from its *domain*, as in SCXML. In SCXML's terms, go-statechart's default transition type, `Normal`, is SCXML's `type="internal"`, which is local when it can be; `Reenter` is SCXML's default, `type="external"`; and go-statechart's `Internal` is SCXML's targetless transition. Its target is the state it finally lands on, after resolving any choices on the way. A choice is shorthand for the transitions it stands for, so it plays no part in the domain. The whole machine sits inside an implicit top state, which is a composite, so every transition has a domain.

- **The domain.** If the transition isn't a `Reenter`, its source is a composite, and its target is inside the source, the domain is the source. This is a *local* transition: the source isn't exited. Otherwise the domain is the innermost composite that's a proper ancestor of both source and target. A parallel state is never a domain, because exiting part of one would leave its regions out of step.
- **The exit set** is every active state below the domain, exited innermost first.
- **The entry set** is the path from below the domain down to the target, then the target's default entry (its initial child, recursively), outermost first. Entering a parallel state enters all its regions: the one on the path to the target, and the others by their defaults.

What that means in practice:

| Transition | Exits | Enters |
|---|---|---|
| `{From: Running, To: Exited}`, `Exited` inside `Running` | `Running`'s active descendants | the path to `Exited` |
| `{From: Working, To: Idle}`, both under `Running` | `Working`, `Busy` | `Between`, `Idle` |
| `{From: Working, To: Busy}`, target an ancestor | `Working`, `Busy` | `Busy`, then its initial child |
| `{From: Stalled, Type: Reenter}` | `Stalled` and its descendants | `Stalled`, by default |
| `{From: Running, Type: Reenter, To: RunningH}` | `Running`, recording its history | `Running`, then back to what it had |
| `{From: P, To: x}`, `P` parallel, `x` in one of its regions | `P`, all its regions | `P`, every region: `x`'s down to `x`, the others by default |
| `Internal`, `Ignore` | nothing | nothing |

- **`Reenter`** restarts its source: the domain is always a proper ancestor, so the source is exited and entered again. Without `To` it lands on the source's default entry; with `To`, which must be inside the source, it lands there.
- **No transition crosses between regions, or resets one.** Three kinds of transition would exit the whole parallel state and reset its other regions, which is never what's meant:
  - a transition whose source and target are in different regions of the same parallel state (a target that is itself a region counts as in that region)
  - a transition from inside a region to the region itself
  - a `Reenter` on a region

  `Define` rejects all three. Targeting the parallel state itself, or a `Reenter` on it, is fine: that restarts every region, deliberately. One region moves another by raising an event that the other handles. Leaving a parallel state for a state outside it, from any region, is fine. It exits every region.
- **The static rules apply to every route.** A transition that goes through choices is checked on each route through them, to each final target. That covers:
  - crossing or resetting regions
  - targeting a parent's history from inside it (see History)
  - a `Reenter` whose final target isn't inside its source

  A route that lands back on the source is allowed: it's a choice's way of saying "stay", and it exits and re-enters the source like a `Reenter`.
- **Choices are resolved while choosing.** Conflicts (rule 4 of Choosing transitions) need exit sets, which need the final targets, so choices are resolved then. Guards are pure, so resolving them early changes nothing.

### Executing a microstep

The chosen transitions run as one microstep, in this order:

1. **Resolve the target configuration.** The order is:
   - Work out each transition's exit and entry sets: choices are resolved by their branches (see Choices), and entering a composite or parallel state enters its defaults.
   - The new history records: every composite in an exit set that has a history state records what it had active when it was exited.
   - Then history states in the entry sets are replaced by their records, the ones just written included (see History).

   All of this happens before any action runs, so the actions and the commit see the final target.
2. **Copy the context.** The actions work on `c.Clone()`, so the current context is untouched until the commit.
3. **Exit actions,** in exactly the reverse of the order the states would be entered: innermost first, and the last region first, as SCXML exits in reverse document order.
4. **Transition actions,** in the order the transitions were chosen: the document order of the leaves they were chosen for. A transition that went through choices runs, after its own actions, the actions of each branch it took, in the order it took them.
5. **Entry actions,** outermost first, depth first, and regions in declaration order: for `P{R1{y1}, R2{x2}}`, that's `P`, `R1`, `y1`, `R2`, `x2`. Exits of the same states run `x2`, `R2`, `y1`, `R1`, `P`.
6. **Commit.** `OnCommit` runs once per microstep, with a `Commit`: the event, the whole before and after snapshots (configurations and history records), and the context before and after the actions. It runs for every microstep that took a transition, internal ones and a `Reenter` included, as the context may have changed even when the configuration didn't. The hook decides whether there's anything to write by comparing `After` with what it last saved, not with `Before`: the owner may have changed the context between `Fire`s (below), and that change is in both. A microstep of only `Ignore`s ran nothing and doesn't commit.
   - **If the commit fails,** the microstep is aborted: the copy is thrown away, with the effects and raised events the actions produced. The configuration, history records and context are as before it. `Fire` returns `ErrCommit` wrapping the error.
7. **The move takes effect.** The configuration becomes the target, and the copy becomes the current context.
8. **Effects** are appended to the result in the order they were produced:
   - the exit actions' effects
   - then, transition by transition, that transition's static effects (`Emit`) followed by those its actions emitted, then the same for each branch it took
   - then the entry actions' effects
9. **Raised events.** Events raised by any action join the machine's internal queue. `Fire` then handles each in turn as its own microstep, until the queue is empty, so they're handled before anything the owner fires next.

During exit and transition actions, an action's `out` shows the old configuration; during entry actions it shows the new one, the one the commit is about to save. `out.Exited(s)` answers the same in every action: whether this microstep exits `s` itself. A composite whose children change isn't exited. An entry action can tell a real move from a re-entry with it: entering `Working` from `Idle` exits `Idle`, a `Reenter` on `Working` exits `Working`. Nothing is exited by `Start`.

**Notes.** `out.Note(s)` adds a detail to the microstep's `Commit.Notes`, in the order the actions ran, for what a static name can't say: "exit 3", "attached by" a holder. Each note says where it came from: the region its action belongs to (the innermost region holding the entry or exit action's state, or the transition's source, as in `Taken.Region`), and the transition, for a transition's or a branch's action. So a hook that maps one region's notes to a row picks them out by region, rather than trusting only that region's actions to call `Note`. Notes go only to the commit hook, and a refused commit throws them away with the rest of the microstep's work.

**Errors part-way through a chain.** Each microstep that completed stays done: its configuration, history records, context and effects stand, and its effects are returned. The current context is the `After` of the last microstep that committed. The first error ends `Fire`. Every event `Fire` took but didn't finish is returned in `res.Unprocessed`, in order: the one whose microstep failed, or for `ErrLivelock` the raised event past the limit, and every raised event queued behind it. When the error comes before any microstep (`ErrNotStarted`, `ErrReentrant`), that's `ev` itself. The machine's queue is always empty when `Fire` returns, so nothing the owner hasn't seen is handled later. The owner decides what to do with them: fire them again after a failed commit, say, or log them.

**Bounded chains.** A run of raised events longer than a configurable limit (`Options.MaxChain`, default 64) ends with `ErrLivelock`, as above.

**The result.** `Fire` always returns a non-nil `*Result`, with an error or without, so the owner can read `res.Effects` and `res.Unprocessed` before checking the error.

### Actions and effects

There are two ways for a transition to cause work, and they're used for different things:

| | Actions (callbacks) | Effects (requests) |
|---|---|---|
| Runs | inside `Fire`, synchronously | after `Fire` returns, by the owner |
| For | changing the context in memory: counters, declarations, timestamps | anything with I/O or that can be slow or fail: stopping a conversation, git, sending a message, starting a timer |
| Outcome | none; an action can't fail (below) | reported back by the owner as an event, e.g. `KindStopped` or `KindStopFailed` |
| Testing | assert on the context | assert on `res.Effects` as plain values, with no fakes needed |

- **Order.** `Fire` returns every effect produced during its run-to-completion, across all its microsteps, in the order they were produced. The owner runs them in that order, or starts them in that order if it runs them concurrently. go-statechart doesn't care which.
- **The commit comes first.** Effects are returned only for microsteps that committed. An aborted microstep (`ErrCommit`) returns none, so no external work starts for a transition that was never recorded.
- **An error part-way** returns the effects of the microsteps that completed, alongside the error (see Executing a microstep). Those transitions happened, so their work must still run.
- **Timers are effects too.** An action that wants a timer emits an effect asking for it, and the owner fires the event when it's due.
- **No effects inside the machine.** An action never runs I/O itself: it emits an effect. That's what keeps `Fire` fast and the machine testable, and for slop-bot it keeps slow work off the agent's loop (CONC-4).

**Actions don't return errors.** An action has nothing to fail at: it changes the copy of the context and emits effects, and neither can fail. Anything that can fail belongs in an effect, whose outcome comes back as an event (`KindStopFailed`, say), which the machine handles like any other. That keeps the recorded state truthful and puts failure handling in the definition, where it can be seen. A panic in an action is a programming error: it isn't recovered.


### Choices

A choice is shorthand for guarded transitions: the transition's own guard decides whether it fires, and the choice's branches then decide where it lands.

- **Branches are tried in order,** and the first whose guard passes wins. A choice is declared in one place, as one list, and most choices are priority lists ("an open ask, else a failed turn, else blockers, else a nudge"), so this reads like `if / else if / else`. `Mermaid()` numbers the branches, so the diagram shows the order. This is the one exception to exclusive guards: ordinary transitions are spread across states and levels, so making their order matter would be a trap.
- **A choice is total.** Its last branch has no guard, so a transition that reaches it always lands somewhere.
- **Branches can have names, actions and effects,** as UML's junction segments do. A branch's `Do` and `Emit` run after the actions of the transition that reached it (see Executing a microstep), so one transition into a choice does the work of one transition per outcome. Its `Name` labels it in `Mermaid()` and `Describe()`, and the names of the branches taken are in `Commit.Taken`, so the hook records which way the choice went. A branch without a name is named `Choice --N--> To`, `N` its number from 1, so two branches to one target are told apart.
- **Choices chain, but never in a cycle.** A branch may target another choice or a history state. `Define` rejects any cycle through choices, since guards see the same state all the way round and resolution would never end. A composite's initial child and a history state's `Default` can't be choices: those entries have no transition, so there's nothing for a choice to be shorthand for.
- **Its guards run before any action.** They see the context and the event as they were before the microstep, not changes made by the transition's own actions, because the target must be known before the actions run. In UML terms that makes it a *junction*: UML's *choice* is evaluated after the transition's actions. A decision that depends on what an action did is made by the action raising an event, and the next microstep deciding.

### Self-transitions

| Declared as | Exit and entry | Commit | Use |
|---|---|---|---|
| `Type: statechart.Internal` | No | Yes, with the configuration unchanged, so a change to the context is saved | Change the context without changing state, e.g. steer a running turn |
| `Type: statechart.Reenter` | Yes, for the state and its active descendants | Yes, even when the configuration comes back the same | Restart a state, running its exit and entry actions again, e.g. begin a fresh nudge cycle |

A `Normal` transition whose target is its own source is rejected: it's spelt `Reenter`, so the intent is clear.

An internal transition now commits like any other, so it costs a clone and a hook call, and a hook that returns an error refuses it: a steer can come back with `ErrCommit`, and its event in `Unprocessed`.

### History

A history state is a pseudo-state, a child of the composite state it remembers (its *parent*). A region is a composite, so a region can have one, and a deep history on a composite records through any parallel states nested below it. It has no actions and no transitions of its own; transitions only target it.

- **Recording.** Whenever a microstep exits the parent, the parent's record is set to what it had active at that moment:
  - **deep history** records every active leaf below the parent, through nested composites and parallel regions
  - **shallow history** records only the parent's active child

  The record is replaced on each exit; there is one record per parent, not a stack. A parent with both a deep and a shallow history state keeps the deep record, and the shallow one is derived from it: its active child is the one that contains the recorded leaves. A re-entering self-transition (`Reenter`) on the parent, or on an ancestor of it, counts as an exit and records too.
- **Entering.** A transition targeting a history state enters the recorded states, as an ordinary entry, outermost first with every entry action. Under shallow history, the recorded child then has its default entry: its initial child if it's a composite, every region if it's a parallel state. If the parent has no record yet, the history state's `Default` is used; without one, it's the parent's own initial entry.
- **Within a single microstep,** the records are written as the exit set is worked out, and history is resolved after that, as SCXML does. So a transition that exits a parent and enters it again through its history lands on exactly what it just left. That happens when the transition is declared on an ancestor of the parent: with the agent in `Working`, `{From: Activity, On: KindRefresh, To: RunningH}` exits `Running`, recording `Working`, and comes back to `Working`, running `Running`'s and `Working`'s exit and entry actions.
- **A state can't target its own parent's history from inside without restarting it.** A transition from inside the parent (or from the parent) into the parent's history state is local, so it doesn't exit the parent (see Transition domains), and would land on the record of some earlier exit, which is never what's meant. `Define` rejects it, on every route through choices. `{From: Running, Type: Reenter, To: RunningH}` is the way to restart the parent and come back to where it was.
- **Defaults.** A shallow history's `Default` is a direct child of the parent; a deep history's is any state inside it. Neither may be a choice or a history state, and nor may a composite's `Initial`, so an entry with no record always ends somewhere.
- **Entry actions run again.** Re-entering through history is an ordinary entry, so every entry action on the way down runs. An entry action that should happen once, such as telling the user an agent has stalled, belongs on the transition into the state instead.
- **Choices are never recorded,** because they're transient. A recorded state always exists in the definition, since definitions are immutable.
- **Persistence.** The records are part of the machine's snapshot. The commit hook sees them change, and `Restore` takes them back, so a machine resumed after a restart still remembers where each composite was. A caller that doesn't need that across restarts can store only the configuration, and restored history is then empty, which falls back to the defaults.

**The interrupting state must be outside the parent.** A record is written only when its parent is exited, so a state that interrupts the parent's children can't be their sibling: moving to a sibling doesn't exit the parent. For an agent held at its usage limit, `Held` sits beside `Running`, which holds the history state, as `Activity{Running{..., RunningH}, Held}`.

Use history for "resume exactly where it was" after an interruption, such as an agent held at its plan's usage limit going back to the waiting state it left. Use a choice for "go to where it should be now", when facts may have changed during the interruption.

### Restore

`def.Restore(c, snap, opts)` builds a machine from a snapshot without running any entry action and without calling the commit hook. It fills in ancestors from the active leaves, and each leaf must be in a different region. It rejects:

- a leaf that's unknown or isn't a leaf
- an empty configuration
- two leaves whose lowest common ancestor isn't a parallel state, as two leaves can only be active together in different regions
- a configuration that leaves a region with no active leaf
- a choice or history state among the active states
- a history record for a state with no history state, or one naming states outside its parent
- a deep record whose leaves aren't a legal configuration of the parent, or a record for a parent with only a shallow history state that isn't exactly one direct child, or names a choice or a history state

This is how slop-bot resumes an agent from `state.db`, so it must never quietly fix a stored snapshot that's invalid.

Because no entry action runs, nothing they would have started is running either. An owner that keeps timers or other work going for some states starts them itself after `Restore`, from `m.Configuration()`.

### Concurrency

A Machine isn't safe for concurrent use. Its owner, slop-bot's per-agent actor, is the only goroutine that calls it. Calling `Fire` on a machine from inside its own `Fire` (from an action, the commit hook or the observer) gets `ErrReentrant`; an action should use `out.Raise`. A Definition is immutable and may be shared: `Define` copies the spec, so changing the spec afterwards changes nothing. The snapshots the commit hook and the observer get are copies of their own, which they may keep or change. The contexts in a `Commit` aren't: the hook reads them and leaves them alone.

**The context is the machine's.** Each commit replaces it with the copy the actions changed, so a pointer the owner kept from `New`, or from an earlier `m.Context()`, is stale after the next commit.
- **Between `Fire`s,** the owner reaches the context through `m.Context()` each time, including to load outside facts into it before `Fire`. Such a write goes straight into the live context, outside any commit. A fact a guard only reads needs no saving. A write to something the owner persists is saved by the owner, or at the next commit, which compares `After` with what was last saved.
- **During `Fire`** (from an action, the hook or the observer), `m.Context()` panics. Inside the machine, the context is the one handed over: the copy to an action, `Before` and `After` to the hook. Writing to the live context then would be lost when the copy replaces it, or would survive an aborted commit. Other methods called on the machine from inside show the configuration from before the microstep; actions should read it through `out`.
- **`Start`'s first commit** has the context passed to `New` as `Before`, and so does a `Start` retried after `ErrCommit`. `Restore` takes its context as given, live: nothing is cloned until the first microstep.

**A panic** in an action, in `Clone` or in the hook is a programming error, and isn't recovered. The machine stays usable if the owner recovers it, though. A deferred cleanup clears its queue and its in-`Fire` state, and the configuration and context are as the last committed microstep left them: the copy being worked on is simply dropped. The effects of microsteps that committed earlier in that `Fire` are lost with the result that was never returned. That's the price of a programming error, and the store still says those moves happened.

## Validation

`Define` returns every problem it finds, joined into one error, not just the first.

It rejects:
- a parent or target that doesn't exist, or a cycle of parents
- a state other than the `Root` with no parent, or a state whose ID is the zero value of the state type (a zero `Parent` means none, so the zero value can't name a state: start an `iota` enum at 1)
- a field that doesn't apply to the state's or transition's type, such as an `Initial` on a leaf, `Branches` on a composite, or a `To` on an internal transition. The struct has every type's fields, so these compile, and `Define` names each one
- a composite with no initial child, or an initial state that isn't its child
- a parallel state with fewer than two regions, or a region that isn't a composite
- a choice whose last branch has a guard, a branch other than the last without one, or a choice with transitions of its own
- a state and event kind with more than one transition without a guard (including `Ignore`s), an unguarded transition beside guarded ones (that's what `Else` is for), more than one `Else`, or an `Else` with a guard
- a transition with the zero value of the event kind (start an `iota` enum at 1, so a row that forgets `On` doesn't quietly match the first kind)
- a transition between two regions of the same parallel state, from inside a region to the region itself, or a `Reenter` on a region (see Transition domains), on every route through choices; a `Normal` transition whose target is its source; a `Reenter` whose final target, on any route, isn't inside its source
- a cycle through choices
- a choice or a history state as a composite's `Initial` or as a history state's `Default`; a shallow history's `Default` that isn't a direct child of its parent, or a deep one's outside it
- a non-`Reenter` transition into a history state from its parent or from inside it, on every route through choices (see History)
- a guard or action without a name (see Introspection)
- a `Ctx` type that isn't a pointer: actions change the context, and with a value type every change would be made to a copy and lost
- a history state whose parent isn't a composite, more than one history state of each kind per parent, or a history state with transitions of its own
- a state that can't be reached from the initial configuration, unless it's marked `Unused`
- a state marked `Unused` that *is* reachable from the initial configuration, so the marker is removed once the state is wired in. It's the same idea as a linter's report of an unused suppression.

**Unused states.** `Unused` is for a definition that's still being written: a state that's declared, perhaps with its own transitions, but that nothing leads to yet. The reachability check starts from the initial configuration and from every unused state, so the states that are reachable only through an unused one are exempt too, and don't need marking themselves. Marking a composite or parallel state also covers its descendants. Everything else is still checked on unused states, so their transitions must be valid. `Mermaid()` draws them dashed.

Exclusive guards can't be checked statically. `ErrAmbiguous` catches them when they fire, and the test helpers catch them in tests (below).

## Introspection and observability

- **`Configuration`, `Is` and `Can`:** for callers and tests.
- **Names.** Every guard and action has a `Name`, which `Define` requires, because Go has no usable name for a closure: one made by a helper such as `on` reports itself as `on[...].func1`. The diagram, the listing and the observer all show the names. An effect is shown by its type.
- **`def.Mermaid()`:** draws the definition as a state diagram, with regions as parallel blocks, guards as edge labels, and choice branches numbered in order. It leaves `Ignore` transitions out, as self-loops that say nothing happens: in slop-bot's agent machine they were over half the edges. `Mermaid(statechart.ShowIgnores())` draws them. `Describe()` always lists them. slop-bot's docs can embed the agent machine and regenerate it, with a golden test so the diagram can't drift from the code.
- **`def.States()`:** every state's ID in document order, pseudo-states included, for an owner's own tables and checks.
- **`def.Inside(s, anc)`:** whether `s` is a proper descendant of `anc`, false for a state the definition doesn't have, for checks over `Taken`'s sources.
- **`def.Fallbacks()`:** the event kinds that a state, and a state inside a parallel state at or below it, both take a transition on, `Ignore`s aside, in the order their first transitions are declared. Only those can run a fallback beside a region's own transition (rule 3 of Choosing transitions). It says where to look, not that it happens: guards, and rule 4 dropping an outer transition that exits what the inner one does, decide that, and `charttest.Exhaust` checks it.
- **`def.Describe()`:** a text listing of the definition: the state tree, indented, with each state's transitions under it. It's the reading view of the hierarchy for anyone without a diagram renderer, agents included, and it gets a golden test too.
- **An `Observer`** (`Options.Observer`): called with each microstep that committed, after the commit, as a `*Microstep`: the move the hook saved, without the contexts, in a copy of its own. An aborted microstep is reported by `Fire`'s error instead. It's also called with each ignored or unhandled event, as a `*Drop` with the snapshot it was dropped in, so a test can check an event is never dropped where it mustn't be. Both take a struct so that what they're told can grow without breaking every observer. `statechart.Observers(a, b, ...)` tells several, in order, so a logger and an owner's own observer can both watch. The caller supplies the logger, as the repo's rule is to inject loggers. go-statechart doesn't log.

## Helpers

These come from slop-bot's review of the API before its first version (2026-11-29). Each saves an owner code it would otherwise write for itself. They add to the API and change nothing in it.

- **`Generations[N]`,** a value kept in the context, which hands out and checks generation numbers by name. `Arm(name)` returns a new generation and makes it the current one, `Disarm(name)` leaves none current, `Current(name, gen)` reports whether `gen` is the current one, `Armed(name)` whether there's one at all, and `Gen(name)` what it is. Its `Clone()` is deep, and its zero value is ready to use. It's how stale events are recognised:
  - a timer that fired after it was stopped, or was armed again
  - a harness event from a conversation a runner has replaced
  - the outcome of an effect the machine has since moved past

  It marshals to JSON with its counter, so a persisted context keeps the guarantee across a restart, and it has an `Equal` method for comparing contexts. The timer recipe below shows the use. There is no separate timer type: the library can't construct an owner's timer effects, and a generation is all a timer needs from it.
- **Transition names.** `TransitionSpec.Name` is optional. When set, it names the transition everywhere a transition is named: in `Mermaid()`, `Describe()`, errors, the observer, `Taken` and `Note.Transition`. Otherwise it's `From --On--> To`. `Taken` lists the microstep's transitions, in the order they ran, each with its name, region, source, final target and the choice branches it took, so a hook can record a reason with each move, and tell apart a parallel move whose regions take transitions of the same name.
- **`def.Complete(snap)`** returns a full snapshot from a partial one. Each region with no active leaf in it gets its initial entry, worked out as `Start` would but with no action run. A deep history record is filled in the same way, inside its parent, and comes back in document order, so a snapshot saved before a definition gained a region completes whole, its records included. A shallow record names one child, not leaves, so it's kept as given. The records are then checked as `Restore` checks them. It errors on a snapshot it can't complete, such as two leaves in one region. `Restore` stays strict: an owner that persists only part of the configuration calls `Complete` first, so filling in is always a visible step.
- **`def.LeafIn(snap, region)`** returns the active leaf inside `region`, for a hook that persists one region. `ok` is false when there's none, or when there's more than one, because `region` contains parallel states.
- **`chartslog`** is an `Observer` that logs to a `*slog.Logger`, with the logger passed in. Each microstep that committed is a line, at info unless `WithLevel` says otherwise: its event kind, transitions (each with the choice branches it took, as `name [branch, ...]`), the leaves before and after, and the notes, if any; nothing is formatted when the level is off. An unhandled event is a line at warn, and an ignored one at debug, each with the leaves it was dropped in. `WithAttrs` adds attributes to every line, such as an agent's id.

- **`chartactor`,** an optional package that runs a machine as an actor: the mailbox, `Post` and `Call` with replies, durable events, tracked and scoped effect work, `Close`, and an in-order retry after a refused commit. Its design is `docs/chartactor.md`, and it's built.

## Recipes

Patterns an owner needs, with no machinery of their own.

- **Facts a guard needs.** Guards are pure, so the owner loads outside facts before `Fire`: into the event, or into `m.Context()`. A fact needed only mid-chain is different. For example, the settling at a turn's end needs the open asks, the blockers and the ticket's status. There, the transition that reaches the decision emits an effect to fetch the facts and enters a state that waits for them. The fetch's outcome is an event carrying the facts, and that event's transition goes to the choice. In slop-bot, the turn region's `Settling` state is that wait.
- **Time.** Actions have no clock, so an event that needs the time carries it: the owner sets `At time.Time` on the event before firing it, and an action copies it into the context, e.g. the time a state was entered. Tests then set the time too.
- **Timers.** An entry action arms a generation, `gen := c.Timers.Arm(name)`, and emits `StartTimer{name, after, gen}`. The exit action disarms it and emits `StopTimer{name}`. The owner fires `Timeout{name, gen}` when the timer goes off. The transition on `Timeout` is guarded by `c.Timers.Current(ev.Name, ev.Gen)`, with an `Else` that ignores it. So a timer that fired just as it was stopped, or that was armed again, is dropped. `examples/connsup` is the worked version.
- **Where a reply goes.** Each action sees the changes of those that ran before it: exits, then transitions and their branches, then entries. A reply or an effect whose value a transition's action works out goes on that transition, or on an entry action, not on the exit of the state being left, which runs first.
- **Moves that must go together are one microstep.** Each microstep commits on its own, a raised event's included, and a refused commit ends the `Fire` with the earlier microsteps done (Errors part-way through a chain). So a move made of a transition and the raised event it starts can be saved half done: in the rollout example, a health breach raises `Abort`, and a store that refuses `Abort`'s row leaves the saved state breached but still rolling out, a state no event reaches. When the second half must not be lost, make it the same microstep: one transition with the whole move, or a choice that branches to where the raised event would have gone. When it can't be, the owner handles the half-done state on restart, as the rollout example's `Recover` does for a row saved in `Breached`, and gives `charttest.Exhaust` a seed in it (`x.From`), so it's explored.
- **Persisting one region.** A hook that stores only one region's leaf reads it with `LeafIn(c.To, region)`. On restart, it rebuilds the snapshot with `Complete`. Under "carry on, save later", the hook returns nil when the write fails, and the owner marks the record dirty and rewrites it later. The hook may keep values it derived, such as the leaf or the fields it meant to write. It must not keep the contexts, as `After` becomes the live one.
- **Request and reply.** A caller that needs an answer, such as an attach that wants its plan or a reason it was refused, reads it from the result:
  - the effects `Fire` returned
  - the error
  - `m.Context()` after `Fire`

  A refusal is best decided by `Can(ev)` before firing, or by a transition that emits a `Refused{reason}` effect. Under `chartactor`, the result's effects and the context stay on the actor's goroutine, so a call is answered by a `Reply` effect the actor routes to its caller instead. That can come from a later microstep, after asynchronous work. `chartactor`'s design covers it.

## Errors

These are sentinel errors, for checking with `errors.Is`. They wrap details: the state, the event kind, and the transitions involved.

| Error | When |
|---|---|
| `ErrUnhandled` | No transition and no `Ignore` for the event |
| `ErrAmbiguous` | More than one guard passed on one state and kind |
| `ErrConflict` | Two regions chose transitions with overlapping exits |
| `ErrCommit` | The commit hook failed: the microstep was aborted, and what its actions did was thrown away |
| `ErrLivelock` | Raised events went past the chain limit |
| `ErrReentrant` | `Fire` or `Start` was called from inside the machine's own `Fire` or `Start`: an action, the commit hook or the observer |
| `ErrNotStarted`, `ErrStarted` | `Fire` before `Start`, or `Start` twice |
| `ErrInvalidSnapshot` | `Restore` or `Complete` was given an impossible configuration or history record |
| `ErrInvalidSpec` | `Define` found problems in the spec: it wraps every one, joined |

## Testing

- **Unit tests:** one table test per semantic rule: bubbling, inner-wins, ambiguity, else, region dedup, conflict, commit-abort, the order of exit, transition and entry actions, internal against external self-transitions, choice resolution, the raised-event queue and its limit, restore, and validation.
  - **Effects:** static and dynamic effects in production order across microsteps, none for an aborted commit, and those of completed microsteps returned alongside a later error, with the unhandled events in `Unprocessed`.
  - **Domains:** local transitions to a descendant, ancestor targets, exits up to the domain, a parallel source, entering a parallel state's other regions, `Reenter` with and without `To`, the exit and entry order across regions, `Ignore` stopping the search, and every per-route rejection through choices.
  - **History:** deep and shallow recording, through nested composites and parallel regions; the default when there's no record; re-entry running every entry action; `Reenter` on the parent recording; a microstep that exits and re-enters through history; and a snapshot round trip through `Restore`. Every rule is negative-tested: break the rule in the code and its test must fail.
- **Fuzzing:** random sequences of events against several fixed sample machines, checking invariants after every `Fire`:
  - the configuration is legal
  - the commit hook ran exactly once for each microstep that took a transition other than an `Ignore`, and the observer once for each commit that succeeded
  - a failed commit left the configuration, the history records and the context exactly as they were, and returned no effect
  - entry and exit actions balance for every state
  - `Is` agrees with `Configuration`
  - every history record is a legal configuration of its parent, and entering through it yields exactly the recorded states
- **Generated definitions:** a seeded generator (`gen_test.go`) builds random valid definitions: nested composites and parallel states, history in regions, chains of choices with named branches, guards on the event, the context and other regions, raised events, and states declared out of document order. `Define` is its filter, and the states nothing reaches are marked `Unused`. `FuzzGenerated` runs the fuzzing invariants above over them.
- **A golden trace** (`trace_test.go`, `testdata/trace/generated.txt`): 60 generated definitions, 30 events each, with a tenth of the commits refused, and a fifth of the starts refused before succeeding. It records what can be observed:
  - the order actions ran in, raising included, and what each is given and sees: the event, the context, the configuration, and `Exited`
  - effects, in order
  - each commit's snapshots, transitions, `Taken`, notes and contexts; until the commit returns the machine is as it was, and its `After` is then the live context
  - `Can` before each event
  - the observer's calls
  - errors and unprocessed events
  - the configuration and history after each event

  Its randomness is derived by hand from PCG's output, as `math/rand/v2` fixes PCG's algorithm but not how its other methods use it, so a Go release can't rewrite the trace.

  It's the reference for changing how the engine works rather than what it does: making it faster must reproduce the trace exactly. Every order change made deliberately in the engine (effects before or after actions, exit order, entry order, which leaf's candidate comes first) fails it. Regenerate it with `-update` only for a change meant to change behaviour, in its own commit, saying why.
- **A test helper,** `charttest.Exhaust(def, x)`, that explores the configurations reachable from `Start`, breadth first, and fires every event in each. It reports `ErrAmbiguous`, `ErrConflict` and `ErrUnhandled` cases, so a definition's guards and coverage are checked in its owner's own tests.
  - **It carries the context** each event leaves, since guards read it: a state reached only once the context has changed (a number dialled in full, a failure count used up) is explored too.
  - **`x.Key`** decides when two contexts count as the same configuration. Without it, the first context to reach a configuration wins. A key over unbounded data is cut off by `x.Limit`. An exploration a limit cut short sets `Report.Truncated`, and `AssertExhaustive` fails it unless `x.AllowTruncated` says that's expected: a limit too low would otherwise pass as proof.
  - **The result lists the states visited.** `AssertExhaustive` fails for each problem `x.Allow` doesn't accept, and for each state in `x.Reach` never visited, so a test says which states it expects the exploration to cover, and a gap can't pass unnoticed. A test that reads one `Report` several ways, rather than through `AssertExhaustive`, asks `r.Unvisited(x.Reach)`.
  - **Each problem says what kind it is,** in `Problem.Kind`: an event that failed, Start failing, a seed that didn't restore, a broken invariant, a failed step check, or a fallback beside a region's own transition. `Problem.Seed` says which seed's exploration found it, the index into `x.From`, or -1 for Start's, as each configuration is explored once, by whichever path reached it first. `charttest.IsCheckFailure` accepts the problems the owner's own checks raised (an invariant, a step check, or a refusal by `x.OnCommit`), for a test that asserts those elsewhere.
  - **A fallback beside a region's own transition is a problem,** of kind `Fallback`, wrapping `charttest.ErrFallback`: a microstep that took two transitions, one from a proper ancestor of the other's source. Each distinct pair an event takes, across its `Fire`'s microsteps, is a problem of its own, so an `Allow` that accepts one pair can't hide another. As each leaf's search stops at its first candidate, the outer one was reached from another region's leaf: the trap in rule 3 of Choosing transitions. It's checked on every microstep of every event fired, Start's and raised events' included, and `Reached` is the configuration the event reached, or where its `Fire` stopped. A later microstep failing doesn't hide it, nor an `Allow` that accepts that failure: the fallback is reported before the failure. The report has every event that takes a pair, so an `Allow` sees each. A trap in one region is found in every configuration of the others, so `AssertExhaustive` prints each pair once, by its first occurrence that no `Allow` accepts. The message names the event's kind, and each transition's name, source and target, as names needn't be unique. Watching makes each microstep build its move, which costs an exploration a third of its time, so it's done only for a definition whose `Fallbacks()` isn't empty: one with no such kind can't take one. It watches every event, not only those of the kinds listed, as an event of any kind can raise one that is. An owner whose outer transition is meant to run beside the region's, such as one that only counts events, accepts it with an `Allow` func over `errors.Is(p.Err, charttest.ErrFallback)`.
  - **An exploration with nothing to start from,** no `x.NewCtx` and no `x.From`, panics at once, saying so.
  - **`x.From`** adds seeds, each a snapshot and a context restored as a starting point, for states that are costly to reach by events, such as those a recorded run passed through. With no `x.NewCtx`, only the seeds are explored.
  - **`x.Invariant`** is checked on every machine the exploration reaches, the seeds' and Start's included, and a failure is a problem wrapping `charttest.ErrInvariant`, with the configuration that broke it in `Reached`. Each broken configuration is reported once, by the first event found to reach it. It's the rule a definition must keep in every state, such as "a lease is held only while attached", checked across every path to it.
  - **`x.Step`** is checked after every event that succeeded, Start's included, given the configuration it was fired in, the event, the effects its `Fire` returned (its raised events' included), and the machine and context it left. It's for rules about what a step does rather than where it lands, such as "no step emits `Finish` twice", which an invariant can't see. It isn't given the seeds, which no event reached. For Start's step, `Step.Start` is set and `From` is the empty snapshot, as in a `Commit`. Its context is a copy, so the check may change it. A failure is a problem wrapping `charttest.ErrStep`, apart from an invariant's `ErrInvariant` so an `Allow` func can tell them apart, with the configuration reached in `Reached`. Each step is checked once, as each configuration's events are fired once.
  - **`x.Observer`** is given to every machine the exploration makes, to watch each microstep.
  - **`x.OnCommit`** is set as the commit hook of every machine the exploration makes, Start's included, so the owner's hook, such as the mapping from a commit to a stored row, runs on every explored step. An error refuses the commit, as it would in the owner, and shows as a problem wrapping `statechart.ErrCommit`. With several workers it's called in no fixed order, so the hook must decide from its own commit only, for the report to be the same whatever their number.
  - **The report counts** the configurations explored and the events fired, for a sense of an exploration's size.
  - **`x.Workers`** fires events on that many goroutines, by default one per CPU. The search goes a level at a time, and through each level a batch of configurations at a time: each batch's events are fired in parallel, then their outcomes are merged in the order one goroutine would have found them, so the report is the same for any number of workers. Batches bound the memory a level holds. With several workers, the definition's guards and actions and the context's `Clone` run concurrently, each on its own context, and one `Event` value is fired in several configurations at once, so none of them may change anything shared, such as a map in an event. The `Observer` and `OnCommit` are called one call at a time, in no fixed order. A panic or `t.FailNow` in a guard or action reaches the caller as it would with one worker. `Key`, `EventsFor`, `Invariant` and `Step` run on the calling goroutine, a batch at a time: `EventsFor` before the batch is fired, `Key`, `Invariant` and `Step` in the merge. `Workers: 1` is one configuration at a time, as before.
- **A clone check,** `charttest.AssertDeepClone(t, c, opts...)`. It walks a context and its `Clone()` together, by reflection, naming the field for any failure. It fails when:
  - **the two aren't deeply equal.** A `Clone` that drops a field would otherwise pass, and the commit would save, and make live, a context missing it.
  - **they share a pointer, slice or map.** A shallow `Clone` would let an aborted microstep's actions reach the live context, and nothing else would catch it.

  Values that are meant to be shared aren't flagged:
  - `time.Time`, whose copies share a `*Location`, is compared by value
  - channels and funcs are shared by design
  - `charttest.Shared("Logger")` marks other fields (a logger, a read-only config) as deliberately shared

  Every owner's tests call it on a fully populated context.
- **Golden tests** for `Mermaid()` and `Describe()`. The golden files are generated, so their directory gets a `.gitattributes` with `linguist-generated=true`.
- **Tooling:** testify only, and nothing beyond the standard library at runtime.

## How slop-bot's agents would use it

This is an outline, not every state or transition; the mapping is worked out when slop-bot adopts go-statechart. It follows the WP3 inventory and `phase.go`.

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

- **What's stored.** The commit hook writes `state.db` when Activity's leaf changes, or a persisted part of the context does: the declaration and its summary, and the slot carried from a hand-back. It skips the write when only Lifecycle or Turn moved, or the context changed only in memory. Because the hook sees the context the actions produced, a declaration is saved in the same write as the state, which closes the gap between them. The hook compares with the record it last wrote, so a field the actor itself set before `Fire` is caught too.
- **A failed write.** The library aborts a microstep only when the hook returns an error, so the owner chooses. WP3 (d) keeps the move in memory, marks the record dirty and rewrites it later. Its hook does just that: it marks the record dirty, arms the rewrite, and returns nil. An owner that would rather refuse the move returns the error. It then gets the event back in `res.Unprocessed` (a raised one included) to fire again.
- **Restore** takes the stored Activity leaf, with `LifeLive` and `TurnNone`, and the stored history records if Activity has a history state.
- **History:** a deep history state on Activity would let a future `Held` state (the plan's usage limit) resume exactly where the agent was. The return from an abandoned attach stays a choice, because the agent's asks and declarations may have changed while a person was attached.
- **Guards across regions,** such as "parkable only with no turn, while live, and between turns", read the guard's `View`. That takes the place of today's `active()`, which combines five flags.
- **Lifecycle overrides:** "draining from anywhere but ending" is a single transition on a composite holding every Lifecycle state but `Ending`, not one per state.
- **The stall timer** is re-armed by every harness event. The actor does that itself as each event arrives, since it's about the event stream, not the machine's state, and fires a stall event when the timer goes off. Doing it in the machine would need a transition that every state shares, and an inner state handling the same event would shadow it.
- **The event kinds** are WP3 (d)'s `agentEvent` sum type, one kind per trigger in the inventory. The harness events, timers, API calls and ticket syncs all already arrive through one mailbox.
- **External reads** (a ticket's status, open asks, blockers, the nudge count) are loaded into the event, or into `m.Context()`, by the actor before `Fire`. Guards stay pure.
- **Effects** are WP3 (d)'s slow work: stopping or interrupting a conversation, creating worktrees, a TUI send, a delivery. The actor runs them off its loop and posts their outcomes back to its mailbox as events.

## Project setup

- **Code:** the package `statechart`, plus `charttest` for test helpers, `chartslog` for logging, `chartactor` for running a machine as an actor (`docs/chartactor.md`), and three worked examples in `examples/`: telephone, connsup and rollout. Go 1.27.5 or later, generics throughout.
- **Quality tooling** (`CONTRIBUTING.md`): `test.sh` lints (any finding fails) and runs `go test -race`, fuzz seeds included; `quality.sh` ratchets coverage; `mutation.sh` ratchets mutation scores, weekly; `scan.sh` runs govulncheck and gitleaks. The tools are pinned in their own module, `tools/`, so the library takes no dependency on them.
- **CI:** GitHub Actions run the same scripts, plus CodeQL, with actions pinned by SHA.
- **Releases:** semver tags, each with its entry in `CHANGELOG.md`: what changed, and for a breaking change, how to move to it. slop-bot requires a tagged version, so it doesn't need a `replace`.

## Decisions

These were open questions in the first draft. The user's answers, 2026-11-29:

1. **Actions don't return errors.** Failures come back as events, from effects. An action itself can't fail, so there's nothing to roll back for one; an aborted commit throws its work away. The machine itself stays synchronous: `Fire` does all its work before it returns. What makes the whole system asynchronous is that slow or failing work is an effect, run by the owner, with its outcome reported back later as an event.
2. **Conflicts between regions are errors** (`ErrConflict`), not settled by declaration order.
3. **Guards are pure:** no I/O and no `context.Context`. Outside data is loaded into the event or the context before `Fire`.
4. **Choice states are in v1.** A choice is shorthand for guarded transitions: the transition's own guard decides whether it fires, and the choice's guards then decide where it lands. A choice must be total, so a transition that reaches one always lands somewhere.
5. **History records are part of the snapshot,** so they survive a restart when the caller stores them.
6. **An unreachable state fails the build,** unless it's marked `Unused`. Unfinished states can then sit in a definition while it's being written (see Validation).
7. **Five type parameters,** hidden behind aliases at the call site.
8. **Durable effects are left for later** (see Non-goals).

From the API prototypes, since replaced by the engine, 2026-11-29:

9. **A definition is data,** a `Spec` of struct literals, not a fluent or nested builder. Each row stands alone, which suits searching and editing, by people and agents alike, and suits large machines. The hierarchy is read from `Mermaid()` and `Describe()`. A nested builder may be added later as a front end that produces a `Spec`.
10. **A choice's branches are tried in order,** first match wins. Ordinary transitions keep exclusive guards.
11. **Guards and actions get a read-only `View` of the configuration,** instead of reaching the machine through the context. Nothing has to be wired up after `New` or `Restore`, a guard can't fire the machine, and what it sees is exact: the configuration before the microstep.
12. **Type parameters have descriptive names** (`State`, `Kind`, `Event`, `Ctx`, `Effect`) in declarations, as godoc shows them. Method receivers may use short names.

From the second review, of the design against itself and the prototype, 2026-11-29. Each resolves a gap or a contradiction; the user can revisit any of them:

13. **Transition domains follow SCXML** (Transition domains): the least common composite ancestor, entering every region of a parallel state on the way. A target inside a composite source is a *local* transition that doesn't exit the source. `Reenter`, with an optional `To` inside the source, restarts it. In SCXML's terms the default type, `Normal`, is `type="internal"`. Transitions between two regions of one parallel state, into a region from inside it, and a `Reenter` on a region, are rejected.
14. **`Ignore` is a candidate,** so it stops the search for its leaf. It may be guarded, but has no target, actions or effects.
15. **History is resolved after the exits record,** as in SCXML, so a parent exited and re-entered through its history in one microstep lands on what it just left. A local transition into a parent's history from inside the parent is rejected (`Reenter` with `To` is the way). History states belong to composites only, and no `Initial` or `Default` is a choice or a history state.
16. **An error part-way through a chain** leaves the completed microsteps done, and returns the unhandled events in `res.Unprocessed`. The queue is always empty when `Fire` returns, and the result is never nil.
17. **Machines start explicitly:** `New`, then the hooks, then `Start(ctx, ev)`, which runs the initial entry and commits it, like any microstep.
18. **Guards and actions are named,** with `Name` required, so the diagram and listing can label them.
19. **Validation also rejects** choice cycles, an unguarded transition beside guarded ones, a zero event kind, a `Normal` self-transition (spelt `Reenter`), and a `Ctx` that isn't a pointer.
20. **A failed commit is the owner's to handle:** returning an error aborts the microstep, and returning nil after marking a record dirty keeps the move (slop-bot's WP3 behaviour).

From the user, deciding the last open question, 2026-11-29:

21. **The commit sees the context** (the open question from the second review; user's answer, 2026-11-29). Actions run on a deep copy of the context, then the commit saves the move and the copy together, then both take effect. The guarantee becomes "commit before anything outside the machine sees the move", which is what "commit before any action" was for. The costs are accepted:
    - the context type has a deep `Clone()`, checked in its owner's tests by `charttest.AssertDeepClone`
    - the owner reaches the context through `m.Context()` each time
    - the hook runs for internal transitions too, and decides whether to write by comparing `After` with what it last saved

From slop-bot's first real definition (35 states, 222 transitions), 2026-11-29, approved by the user for v0.3.0:

22. **Choice branches have a name, actions and effects** (`BranchSpec` gains the `Effect` type parameter), run after the transition's own. The branches taken are named in the commit.
23. **The commit says more:** `Commit.Taken`, each transition with its region, source, target and branches, beside `Commit.Transitions`, which stays as it was; and `Commit.Notes`, the details actions add with `out.Note`.
24. **Actions can ask what the microstep exits,** with `out.Exited(s)`. `Out` gains `Note` and `Exited`, so a hand-written `Out` in an owner's test needs both.
25. **`Mermaid()` leaves ignores out by default;** `ShowIgnores()` draws them.
26. **`charttest.Exhaust` explores from seeds** restored from snapshots, checks invariants after every event, and passes an observer to its machines. It keys configurations by state index, not by printing them.
27. **`chartactor`'s `AfterEvent` gets a `Handled`:** the event and its error beside the view, the context and the `Work`, so the owner can log refused moves.

From the user, 2026-11-29, for v0.4.0:

28. **`charttest.Exhaust` explores in parallel,** on `Exploration.Workers` goroutines (one per CPU by default), with a report that doesn't depend on the number. It numbers states once, from `Definition.States()`, so the workers can key configurations without sharing anything they change.

From slop-bot's adoption on v0.4.0 (a commit hook that persists each step, and its exhaustive tests), approved by the user for v0.5.0, 2026-11-30. Three of them change the API, which a v0 release may:

29. **Notes say where they came from:** `Commit.Notes` is a `[]Note`, each with its text, region and transition, so a hook picks one region's notes out by region rather than by convention.
30. **`Observer.Dropped` gets the snapshot** the event was dropped in, as `Microstep` gets the snapshots it moved between. Every `Observer` needs the new parameter.
31. **`charttest.Exploration` gains the `Effect` type parameter,** for `x.Step`, a check given each step's event and effects. It also gains `x.OnCommit`, the owner's commit hook run on every explored step, and the report counts the configurations explored and the events fired.
32. **Start's event may be the zero `Event`:** the engine never calls its `Kind`, so an owner needn't keep a kind for it.

From the tech-debt review, approved by the user for v0.6.0, 2026-11-30, with slop-bot's agreement. They change the API, as a v0 release may, so that later growth doesn't:

33. **The observer is told in structs:** `Microstep(*Microstep)` and `Dropped(*Drop)`, so what it's told can grow without breaking every observer, as decision 30 did. `Commit` embeds the `Microstep`, so the hook and the observer are told the same move, each in a copy of its own. `statechart.Observers` tees several.
34. **`Commit.Transitions` goes:** it was `Taken[i].Name`.
35. **Start is a flag, not an empty `From`:** `Microstep.Start` and `charttest.Step.Start`, with `From` the empty snapshot in both.
36. **`Note.Taken`** is the index of the note's transition in `Taken`, as names needn't be unique.
37. **`charttest`'s report says more and asks less:** `Problem.Kind` and `Problem.Seed`, `IsCheckFailure`, `Report.Unvisited`, a `Step` given a copy of the context, and an `Exploration` with nothing to start from caught at once. `chartactor.Post` loses the options it ignored.
38. **`charttest.Exhaust` reports a fallback beside a region's own transition** (problem kind `Fallback`), on by default: the rollout example shipped with one. An exploration that passed may fail now. `def.Inside` is what it checks with, and `def.Fallbacks` says whether there's anything to check.
39. **`Complete` fills in deep history records,** not just the leaves: a record saved before a definition gained a region is missing it too, and filling only the leaves left `Complete` rejecting the snapshots it exists for. `Restore` stays strict. `chartslog` logs the choice branches taken, and `Taken.To` stays the history state as declared: where a re-entry landed is a set, already in `Microstep.To`.
