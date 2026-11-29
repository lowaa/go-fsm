# go-fsm

A typed, deterministic statechart library for Go.

- **Hierarchical and parallel states.** Events bubble up from the active leaves, the inner state wins, and parallel regions are all active at once.
- **Actions on states and transitions** (Moore and Mealy): entry, exit and transition actions.
- **Guards** that are pure functions of the context, the event and a read-only view of the configuration.
- **Choices**, whose branches are tried in order.
- **Deep and shallow history.**
- **Internal and re-entering self-transitions**, and `Ignore` for events that are deliberately dropped.
- **Saving before anything is seen.** Each microstep's actions run on a copy of the context. A commit hook saves the move with the new context before it takes effect, and a failed save changes nothing.
- **Effects.** Work with I/O, or that can be slow or fail, is returned to the owner to run. Its outcome comes back as an event, so the machine stays synchronous, fast and testable.
- **Restore from a snapshot**, without running entry actions.
- **Validation up front.** `Define` reports every problem in a definition at once, and `Mermaid()` and `Describe()` draw and list it.

```go
def, err := fsm.Define(&fsm.Spec[State, Kind, Event, *Ctx, Effect]{
    Root: Root,
    States: []fsm.StateSpec[State, Event, *Ctx, Effect]{...},
    Transitions: []fsm.TransitionSpec[State, Kind, Event, *Ctx, Effect]{...},
})
m := def.New(&Ctx{}, nil)
m.OnCommit(save)
res, err := m.Start(ctx, Spawned{})
res, err = m.Fire(ctx, ev)
for _, f := range res.Effects { run(f) }
```

- `docs/design.md`: the design, with its semantics and the decisions behind it.
- `examples/telephone`: a classic telephone line, with an interactive CLI.
- `examples/connsup`: a connection supervisor, with external timers, retries with backoff, and dials and pings that can fail.
- `fsmtest`: `AssertDeepClone` for a context's `Clone`, and `Exhaust`, which fires every event in every reachable configuration.
- `CONTRIBUTING.md`: how to build, test and lint it.
