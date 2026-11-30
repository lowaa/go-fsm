# rollout

A canary-deployment controller, as an example of go-fsm. It rolls a new version out to production in steps: it shifts a share of the traffic to the canary, waits for the bake time while it watches the canary's health, and moves to the next step. It rolls back when the health checks breach their limit. Some steps need a person's approval before they promote. The controller can be paused, and restarted mid-rollout from what it saved. Tools in this space, such as Argo Rollouts, work along these lines. This one is small, runs against fakes, and is written to show the library's features where a real controller would need them.

## How it is split

The machine decides, and `fsmactor` runs it, as in `examples/connsup`.

- **The machine** (`machine.go`, `model.go`) is a go-fsm definition. Its actions change a copy of the context and emit effects. They never do I/O.
- **The controller** (`controller.go`) wraps an `fsmactor.Actor`:
  - `Start`, `Pause`, `Resume` and `Abort` post events.
  - `Promote` is a `Call` that returns once the promoted step's traffic has shifted.
  - `Approve` is a durable `Call`, as an approval is stored before it's sent.
  - `AfterEvent` publishes a `Status`.
- **The runner** (`runner.go`) is the actor's `fsmactor.Runner`. It does the effects against the `Cluster` (create and delete the canary, set the traffic weight) and the `Metrics` source, and posts the outcomes back as events. Shifting traffic is work scoped to `Shifting`, and deleting the canary after a rollback waits, through `AfterScope`, for that work to return. Timers are `w.After`, stopped through their `Pending`.
- **The audit log** (`audit.go`) is the commit hook. It saves one row per microstep, with the move and the notes of the Traffic and Health regions, picked out by `Note.Region`, and the snapshot to restart from. When the store refuses a row, the move doesn't happen. The actor holds the event and retries it with backoff (`RetryPolicy` with `Factor` and `Max`).
- **The CLI** (`cmd/rollout`) replays a scripted deploy against the fakes, a good one or a bad one, and prints the audit log as it goes.

Everything outside the process (`Cluster`, `Metrics`, `AuditStore`, `Clock`) is an interface in `ports.go`, so the tests use fakes and no real time.

## The rollout

`Rollout.Steps` is the traffic weights in order, such as 10, 25, 50, 100, and `Rollout.Gated` the steps that need an approval before they promote.

- **Preparing** creates the canary, as work scoped to the state. It moves on to `Progressing` once the canary is ready, or to `Failed` if it can't be created.
- **Progressing** is a parallel state with three regions:
  - **Traffic:** `Shifting` sets the step's weight (work scoped to `Shifting`). `Baking` arms the bake timer. The bake timer's `Timeout` goes to the `Advance` choice. `Advance`:
    - promotes to `Done` after the last step;
    - waits in `Baking` while Health isn't `Healthy`, or while the step is gated and Approval isn't `Approved`;
    - otherwise moves to the next step, back in `Shifting`.

    `RestartBake`, a `Reenter` on `Baking`, re-arms the timer from the start.
  - **Health:** each metrics sample goes to the `Judge` choice, whose branches lead to `Healthy`, `Degraded` or `Breached`. `Breached`'s entry action raises `Abort`.
  - **Approval:** `Approve` moves `Pending` to `Approved`. The next step resets it.
- **Abort**, raised by a breach or posted by a person, leaves `Rollout` for `RollingBack`. `RollingBack` sets the weight to 0, deletes the canary once the shift work has returned, and ends in `Failed`.
- **Pause** leaves `Rollout` for `Paused`, stopping its timers and scoped work. **Resume** goes back through `Rollout`'s deep history to exactly where it was, every region included. The bake timer starts over.

## What it shows

| Feature | Where |
|---|---|
| Hierarchy, and a parallel state whose regions read each other | `Advance`'s guards read Health and Approval |
| Choices with named branches, their own actions and effects | `Advance` and `Judge`: each branch notes why it was taken |
| Deep history | `Resume` returns to the step, the bake and the health state |
| `Reenter`, internal transitions, raised events | `RestartBake`, metrics samples, `Breached` raising `Abort` |
| `fsm.Generations` | the bake timer, so a stale `Timeout` is ignored |
| `Commit` with `Taken` and `Notes`, by region | the audit rows (`audit.go`) |
| `Restore` and `Complete` | restarting mid-rollout, including from a row an older version saved, before the Approval region existed |
| `fsmactor`: `Call` with a deferred reply | `Promote` returns once the next step's weight is set |
| `fsmactor`: a durable `Call` | `Approve` |
| `fsmactor`: `GoScoped`, `AfterScope`, `After`, `RetryPolicy` | shifting, deleting the canary, the bake timer, the audit store |
| `fsm.Observers` and `fsmslog` | the CLI logs every microstep, beside the controller's own observer |
| `fsmtest.Exhaust` | seeds, `EventsFor` (current and stale timeouts), an `Invariant`, a `Step` rule, and the audit hook through `OnCommit` (`machine_test.go`) |

## The machine

Generated by `Definition.Mermaid()`. `go test ./examples/rollout -run TestReadmeDiagram -update` rewrites it, and the test fails when it is stale.

<!-- diagram:start -->
<!-- diagram:end -->

## Tests

- `machine_test.go` drives the machine alone, compares the effects, and explores it exhaustively:
  - **The invariant:** the weight never exceeds 100, and is never above the current step's weight. Nothing is promoted while Health is `Breached`.
  - **The step rule:** no step sets the weight twice.
  - **`OnCommit`:** every commit maps to an audit row whose notes are its regions'.
- `controller_test.go` runs whole rollouts against a fake cluster, metrics source, audit store and clock. It covers:
  - a good rollout, and a bad one that rolls back;
  - a pause and resume mid-bake;
  - a gated step, promoted by `Promote`;
  - an audit store outage, retried with backoff;
  - a restart from the audit log.
- `cmd/rollout` has a golden test of its output for the scripted good and bad deploys.
