# rollout

A canary-deployment controller, as an example of go-fsm. It rolls a new version out to production in steps: it shifts a share of the traffic to the canary, waits for the bake time while it watches the canary's health, and moves to the next step. It rolls back when the health checks breach their limit. Some steps need a person's approval before they promote. The controller can be paused, and restarted mid-rollout from what it saved. Tools in this space, such as Argo Rollouts, work along these lines. This one is small, runs against fakes, and is written to show the library's features where a real controller would need them.

## How it is split

The machine decides, and `fsmactor` runs it, as in `examples/connsup`.

- **The machine** (`machine.go`, `model.go`) is a go-fsm definition. Its actions change a copy of the context and emit effects. They never do I/O.
- **The controller** (`controller.go`) wraps an `fsmactor.Actor`:
  - `Start`, `Pause`, `Resume` and `Abort` post events.
  - `Promote` is a `Call` that returns once the promoted step's traffic has shifted. The branch that promotes emits a `Defer`, and the transition that sees the weight set emits the `Reply`.
  - `Approve` is a durable `Call`, as an approval is stored before it's sent.
  - `AfterEvent` publishes a `Status`.
  - `Run` ends with its `ctx`, and `Close(ctx)` stops it and waits for its work. A rollback under way is owed, so it carries on, but only as long as `Close`'s `ctx` allows: a cluster that never answers can't hold `Close` for ever.
- **The runner** (`runner.go`) is the actor's `fsmactor.Runner`. It does the effects against the `Cluster` (create and delete the canary, set the traffic weight) and the `Metrics` source, and posts the outcomes back as events. Creating the canary is work scoped to `Preparing`, shifting traffic to `Shifting`, and a sample to `Health`. The rollback waits, through `AfterScope`, for the create and shift work it cancelled to return. Timers are `w.After`, stopped through their `Pending`.
- **The audit log** (`audit.go`) is the commit hook. It saves one row per microstep, with the move, the notes of the Traffic and Health regions, picked out by `Note.Region`, the other notes, and the snapshot and context to restart from. When the store refuses a row, the move doesn't happen. The actor holds the event and retries it with backoff (`RetryPolicy` with `Factor` and `Max`). The machine's start is the exception: a refused start row ends `Run`, as nothing has started to retry.
- **The CLI** (`cmd/rollout`) replays a scripted deploy against simulated fakes, a good one or a bad one, and prints the audit log as it goes.

Everything outside the process (`Cluster`, `Metrics`, `AuditStore`, `Clock`) is an interface in `ports.go`, so the tests use fakes and no real time.

## The rollout

`Plan.Steps` is the traffic weights in order, such as 10, 25, 50, 100, and `Plan.Gated` the steps, numbered from 1, that need an approval before they promote. (It isn't called `Rollout`, as that is the state.)

- **Preparing** creates the canary, as work scoped to the state. A pause and resume there creates it again, so creating a canary that exists must succeed. It moves on to `Progressing` once the canary is ready, or to `Failed` if it can't be created.
- **Progressing** is a parallel state with three regions:
  - **Traffic:** `Shifting` sets the step's weight (work scoped to `Shifting`). A shift that fails raises `Abort`. `Baking` arms the bake timer. The bake timer's `Timeout` goes to the `Advance` choice, and so does `Promote`. `Advance`:
    - waits in `Baking` while Health isn't `Healthy`, or while the step is gated and Approval isn't `Approved`;
    - promotes to `Done` after the last step;
    - otherwise moves to the next step, back in `Shifting`.

    Waiting re-enters `Baking`, so the bake starts over, to check again when it ends. A `Promote` that waits is answered with the reason, `ErrNotPromoted`. `RestartBake`, a `Reenter` on `Baking`, re-arms the timer from the start: Health raises it when the canary recovers, so a step promotes only after a whole bake in good health.
  - **Health:** `Health` arms the sample timer, whose `Timeout` is an internal transition that asks for a sample and re-arms it. Each sample goes to the `Judge` choice, whose branches lead to `Healthy`, `Degraded` or `Breached`. A sample that can't be taken counts as bad, and so does one that hasn't come by the time the next is due: with a metrics source slower than the sampling, every answer would otherwise be stale, and the canary would promote unchecked. `Breached`'s entry action raises `Abort`.
  - **Approval:** `Approve` moves `Pending` to `Approved`. The next step resets it: Traffic can't move another region, so it raises `StepStarted`, which Approval handles.
- **Abort**, raised by a breach or a failed shift, or posted by a person, leaves `Rollout` (or `Paused`) for `RollingBack`. `RollingBack` sets the weight to 0 and deletes the canary once the create and shift work has returned, and ends in `Failed`. A rollback whose shift to 0 fails keeps the canary, as deleting it would fail the requests still sent to it.
- **Pause** leaves `Rollout` for `Paused`, stopping its timers and scoped work. **Resume** goes back through `Rollout`'s deep history to exactly where it was, every region included. The bake timer starts over.
- **Recover** restarts a machine restored from the audit log. A restore runs no entry action, so nothing they start is running: no timer, shift or rollback. `Recover` is a `Reenter` on `Rollout` through its deep history, which lands exactly where it was and runs every entry action again, and a `Reenter` on `RollingBack`. The controller posts it before `Run`. A Fire never ends in `Breached`, which raises `Abort`, but a row saved as the store refused the `Abort`'s row does: `Recover` then rolls back, and `Shifting`'s entry, which sees `Breached` being entered too, sends the canary no more traffic first.

## What it shows

| Feature | Where |
|---|---|
| Hierarchy, and a parallel state whose regions read each other | `Advance`'s guards read Health and Approval |
| Choices with named branches, their own actions and effects | `Advance` and `Judge`: each branch notes why it was taken |
| Deep history | `Resume` returns to the step, the bake and the health state, and `Recover` restarts it all |
| `Reenter`, internal transitions, raised events | `RestartBake` and `Recover`, metrics samples, `Breached` raising `Abort` and Traffic raising `StepStarted` |
| `fsm.Generations` | the bake and sample timers, so a stale `Timeout` is ignored |
| `Commit` with `Taken` and `Notes`, by region | the audit rows (`audit.go`) |
| `Restore` and `Complete` | restarting mid-rollout, including from a row an older version saved, before the Approval region existed |
| `fsmactor`: `Call` with a deferred reply | `Promote` returns once the next step's weight is set |
| `fsmactor`: a durable `Call` | `Approve` |
| `fsmactor`: `GoScoped`, `AfterScope`, `After`, `RetryPolicy` | creating and shifting, the rollback, the timers, the audit store |
| `fsm.Observers` and `fsmslog` | the CLI logs every microstep, beside the controller's own observer |
| `fsmtest.Exhaust` | seeds, `EventsFor` (current and stale timeouts), an `Invariant`, a `Step` rule, and the audit hook through `OnCommit` (`machine_test.go`) |

## Restarting

A row saves its states by name, not by number, so a version that adds states still reads it. `Config.From` takes the row to restart from, such as the store's last. A row that says it is version 1, written before the Approval region existed, has no leaf in it, nor in its history records. The controller completes it with `Definition.Complete`, which fills in the leaves, and completes each history record as a configuration of its own first, as `Complete` keeps the records as given. A current row is restored as it is: `Restore` is strict, and a current row missing a region is an error, not something to fill in quietly.

## The machine

Generated by `Definition.Mermaid()`. `go test ./examples/rollout -run TestReadmeDiagram -update` rewrites it, and the test fails when it is stale.

<!-- diagram:start -->
```mermaid
stateDiagram-v2
    state Root {
        [*] --> Idle
        Idle
        state Rollout {
            [*] --> Preparing
            Preparing
            state Progressing {
                state Traffic {
                    [*] --> Shifting
                    Shifting
                    Baking
                    state Advance <<choice>>
                }
                --
                state Health {
                    [*] --> Healthy
                    state Judge <<choice>>
                    Healthy
                    Degraded
                    Breached
                }
                --
                state Approval {
                    [*] --> Pending
                    Pending
                    Approved
                }
            }
            state "H*" as RolloutH
        }
        Paused
        RollingBack
        Done
        Failed
    }
    Idle --> Rollout : Start
    Rollout --> Paused : Pause
    Paused --> RolloutH : Resume
    Rollout --> RollingBack : Abort
    Paused --> RollingBack : Abort
    Rollout --> RolloutH : recover: Recover (reenter)
    RollingBack --> RollingBack : recover: Recover (reenter)
    RollingBack --> Failed : RolledBack / rolled back
    Preparing --> Progressing : CanaryReady / first step
    Preparing --> Failed : CanaryFailed / note error
    Shifting --> Baking : WeightSet [step is current] / weight set
    Shifting --> Shifting : ShiftFailed (internal) [step is current] / abort
    Baking --> Advance : Timeout [bake timer is current]
    Baking --> Advance : Promote
    Baking --> Baking : restart bake: RestartBake (reenter)
    Health --> Judge : Sampled [sample is current] / judged
    Health --> Health : sample: Timeout (internal) [sample timer is current, none awaited] / sample, start sample timer
    Health --> Health : sample late: Timeout (internal) [sample timer is current, one awaited] / sample late, start sample timer
    Pending --> Approved : Approve [step is current] / note approval
    Pending --> Pending : Approve (internal) [else] / refuse approval
    Approved --> Approved : Approve (internal) [else] / refuse approval
    Approved --> Pending : StepStarted
    Root --> Root : Promote (internal) / refuse promote
    Root --> Root : Approve (internal) / refuse approval
    Advance --> Baking : 1. health isn't healthy: Health not Healthy / wait
    Advance --> Baking : 2. awaiting approval: gated, Approval not Approved / wait
    Advance --> Done : 3. last step: no step after it / finish
    Advance --> Shifting : 4. next step: else / next step
    Judge --> Breached : 1. limit breached: bad, and the limit's reached / record bad sample, record breach
    Judge --> Degraded : 2. bad sample: bad / record bad sample
    Judge --> Healthy : 3. recovered: the last was bad / recovered
    Judge --> Healthy : 4. good sample: else / record good sample
```
<!-- diagram:end -->

## Using it

```go
ctl, err := rollout.New(&rollout.Config{
    Plan:    rollout.Plan{Steps: []int{10, 25, 50, 100}, Gated: []int{3}},
    Cluster: cluster, Metrics: metrics, Audit: store,
})
if err != nil {
    return err
}
go func() { _ = ctl.Run(ctx) }()
defer func() { _ = ctl.Close(shutdownCtx) }()
if err := ctl.Start(); err != nil {
    return err
}
// ...
err = ctl.Approve(ctx, 3, "alice") // once the approval is stored
weight, err := ctl.Promote(ctx)
```

`go run ./examples/rollout/cmd/rollout -deploy bad` replays the bad deploy.

## Tests

- `machine_test.go` drives the machine alone, compares the effects, and explores it exhaustively, from `Start` and from seeds that a restart can restore but no event reaches: `Breached` with its `Abort` refused, and `Paused` with a history.
  - **The invariant:** the weight never exceeds 100, and is never above the current step's weight. Nothing is promoted while Health is `Breached`.
  - **The step rule:** no step sets the weight twice.
  - **`OnCommit`:** every commit maps to an audit row whose notes are its regions', and every choice taken noted why.
- `controller_test.go` runs whole rollouts against a fake cluster, metrics source, audit store and clock, which the test answers through channels, so no test sleeps. It covers:
  - a good rollout, and a bad one that rolls back;
  - a pause and resume mid-bake;
  - a gated step, promoted by `Promote`;
  - an audit store outage, retried with backoff;
  - a restart from the audit log, including mid-shift, in `Breached`, and from an older row;
  - a rollback that waits for the create or shift it cancelled, and a `Close` bounded by its `ctx`;
  - a sample that comes too late.
- `audit_test.go` completes an older row's history records.
- `cmd/rollout` has a golden test of its output for the scripted good and bad deploys (`testdata/golden`, written by `go test ./examples/rollout/cmd/rollout -run TestGolden -update`).
