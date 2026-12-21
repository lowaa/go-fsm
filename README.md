# go-statechart

A typed, deterministic statechart library for Go.

**Renamed from go-fsm** in v0.8.0. To move from `github.com/lowaa/go-fsm`, see the old and new names in `CHANGELOG.md`.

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
def, err := statechart.Define(&statechart.Spec[State, Kind, Event, *Ctx, Effect]{
    Root: Root,
    States: []statechart.StateSpec[State, Event, *Ctx, Effect]{...},
    Transitions: []statechart.TransitionSpec[State, Kind, Event, *Ctx, Effect]{...},
})
m := def.New(&Ctx{}, nil)
m.OnCommit(save)
res, err := m.Start(ctx, Spawned{})
res, err = m.Fire(ctx, ev)
for _, f := range res.Effects { run(f) }
```

**Performance.** On a machine with two parallel regions, deep history, a choice and raised events, a `Fire` takes two to five microseconds, and about half as long again with a commit hook, which is given snapshots before and after. Run `go test -bench . -benchmem` for numbers on yours.

**Status: 0.x.** The API may still change before 1.0: `CHANGELOG.md` says what each release changed, and how to move to it. Its first user is slop-bot's agent runtime.

The runnable `Example` in `example_test.go` is a complete small machine, and it shows on pkg.go.dev.

- `docs/design.md`: the design, with its semantics and the decisions behind it.
- `examples/telephone`: a classic telephone line, with an interactive CLI.
- `examples/connsup`: a connection supervisor, with external timers, retries with backoff, and dials and pings that can fail.
- `examples/rollout`: a canary-deployment controller, with parallel regions that read each other, deep history, a deferred and a durable call, an audit log that restarts it, and a CLI that replays a good and a bad deploy.
- `charttest`: `AssertDeepClone` for a context's `Clone`, and `Exhaust`, which fires every event in every reachable configuration, from `Start` or from seeds, with events from the context too (`EventsFor`). It can check an invariant in each configuration and a rule on each step (`Step`), run the owner's commit hook on every step (`OnCommit`), and says when a `Limit` cut it short. It runs on one goroutine per CPU by default, so a definition's guards and actions must not share anything they change; `Workers: 1` runs it on one.
- `chartslog`: an `Observer` that logs each microstep, and each dropped event, to a `*slog.Logger`.
- `chartactor`: runs a machine as an actor: a mailbox, `Post` and `Call` with replies that can come from a later microstep, durable events, tracked and scoped work for effects, timers, an in-order retry after a refused commit, and a bounded `Close`. Its design is `docs/chartactor.md`.
- `CONTRIBUTING.md`: how to build, test and lint it.
