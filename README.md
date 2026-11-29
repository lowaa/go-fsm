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

**Performance.** On a machine with two parallel regions, deep history, a choice and raised events, a `Fire` takes a few microseconds. With a commit hook, it takes a few tens of microseconds, as the hook is given before and after snapshots. Run `go test -bench . -benchmem` for numbers on yours.

**Status: 0.x.** The API may still change before 1.0, and its first real user is being written now.

The runnable `Example` in `example_test.go` is a complete small machine, and it shows on pkg.go.dev.

- `docs/design.md`: the design, with its semantics and the decisions behind it.
- `examples/telephone`: a classic telephone line, with an interactive CLI.
- `examples/connsup`: a connection supervisor, with external timers, retries with backoff, and dials and pings that can fail.
- `fsmtest`: `AssertDeepClone` for a context's `Clone`, and `Exhaust`, which fires every event in every reachable configuration, from `Start` or from seeds, and can check an invariant in each. It runs on one goroutine per CPU by default, so a definition's guards and actions must not share anything they change; `Workers: 1` runs it on one.
- `fsmslog`: an `Observer` that logs each microstep, and each dropped event, to a `*slog.Logger`.
- `fsmactor`: runs a machine as an actor: a mailbox, `Post` and `Call` with replies that can come from a later microstep, durable events, tracked and scoped work for effects, timers, an in-order retry after a refused commit, and a bounded `Close`. Its design is `docs/fsmactor.md`.
- `CONTRIBUTING.md`: how to build, test and lint it.
