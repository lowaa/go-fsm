# Changelog

What each release changed. A **breaking** change says how to move to it. Before 1.0, a minor release may break the API. The design behind each change is in `docs/design.md` (its Decisions) and `docs/chartactor.md`.

## Unreleased

### Added
- **`chartactor`: `Handled.Unprocessed`,** the events an error left unhandled, in order: the one that failed, then every raised event queued behind it. The actor drops them, as before, but `AfterEvent` can now log them or `Post` them again. It is empty when `Held`, as the actor then retries them itself. `OnError` is unchanged: it is called once, with the event that was posted. A `Handled` literal that doesn't name its fields, in a test say, now has to.

### Fixed
- **`chartactor`: a panic no longer leaves the call in hand waiting for ever.** When an action, the commit hook, the `Runner` or `AfterEvent` panicked and the owner recovered around `Run`, a `Call` with no reply decided yet waited until its own `ctx` ended, as did an `Inspect` whose function panicked. Both now get `ErrDropped`. The event may have committed before the panic.

## v0.8.0

### Changed
- **Breaking: renamed from go-fsm to go-statechart,** as the library is a statechart library, not a plain FSM. Only names changed: the machine behaves as before. Earlier versions stay available as `github.com/lowaa/go-fsm`.

  | Old | New |
  | --- | --- |
  | module `github.com/lowaa/go-fsm` | `github.com/lowaa/go-statechart` |
  | package `fsm`, at the module root | `statechart` |
  | package `fsmactor` | `chartactor` |
  | package `fsmtest` | `charttest` |
  | package `fsmslog` | `chartslog` |
  | `docs/fsmactor.md` | `docs/chartactor.md` |

  - To move to it, `go get github.com/lowaa/go-statechart@v0.8.0`, change the import paths and the package qualifiers (`fsm.Machine` is `statechart.Machine`), then run `go mod tidy`. Exported identifiers keep their names, so nothing else in the code changes.
  - **Messages carry the new names too.** Errors and panics start with the new package name (`statechart: unhandled event`, not `fsm: unhandled event`), and `chartslog` logs `statechart microstep`, `statechart ignored event` and `statechart unhandled event`. Update any log query or alert that matches the old text. Code that uses `errors.Is` needs no change.
- **Breaking: needs Go 1.27.5 or later,** not 1.25.9. The `go` directive is now 1.27.5 (and the `toolchain` line is gone), so a module that depends on this one must be on Go 1.27.5 or newer, and its own `go` line is raised to match by `go get`. Go 1.25 no longer gets security fixes, and 1.27.5 also fixes GO-2026-7038 in `encoding/json`. Move to it by upgrading your toolchain.

## v0.7.2

### Changed
- **Needs Go 1.25.9 or later,** not 1.27.4. The library uses no language feature or standard library API newer than that, so a module on Go 1.25 can now depend on it. This repository builds with Go 1.27.5 (`toolchain go1.27.5`, which also fixes GO-2026-7038 in `encoding/json`); Go ignores a dependency's `toolchain` line, and `go vet`'s `stdversion` check keeps the code inside the 1.25 floor.

## v0.7.1

### Changed
- **`Complete` fills in deep history records,** as it does the leaves. A snapshot saved before a definition gained a region lacks it in its deep records too, and `Complete` used to reject it. Each record now gets the missing region's default, inside its parent; shallow records are kept as given, and `Restore` stays strict. A snapshot that completed before completes to the same states, but a deep record now comes back in document order, as `Restore` keeps it, not as given. A snapshot with several bad records may report a different one first.
- **`fsmslog` logs the choice branches taken,** with the transition that took them: `Idle --go--> Pick [busy]`. A transition with no choice logs as before.
- **`Taken.To`'s doc says where a re-entry through history landed:** in `Microstep.To` and `Commit.After`. `To` stays the history state.

## v0.7.0

### Added
- **`examples/rollout`,** a canary-deployment controller built on `fsmactor`, with a CLI that replays a good and a bad deploy.
- **`Definition.Inside(s, anc)`:** whether `s` is a proper descendant of `anc`.
- **`Definition.Fallbacks()`:** the event kinds that a state, and a state inside a parallel state at or below it, both take transitions on: the only kinds that can run a fallback beside a region's own transition.
- **Two recipes.** `docs/fsmactor.md` says how to start timers and work again after a `Restore`, for each timer the whole duration or what's left. `docs/design.md` says why moves that must go together belong in one microstep.

### Changed
- **`fsmtest.Exhaust` reports a fallback beside a region's own transition,** as a problem of the new kind `Fallback`, wrapping `fsmtest.ErrFallback`.
  - A transition on an ancestor of a parallel state, meant as "if nothing else handles it", is found by every region that doesn't handle the event. When one side is internal, nothing conflicts, and it runs beside the region's own transition in the same microstep.
  - The rollout example had one: Root refused an `Approve` that the Approval region accepted.
  - Each distinct pair of transitions an event takes is a problem of its own, reported before the failure of any later microstep in the same `Fire`. `AssertExhaustive` prints each pair of transitions once, by its first occurrence that no `Allow` accepts.
  - It watches only a definition whose `Fallbacks()` isn't empty, so other explorations cost what they did.
  - It can't report a fallback that runs beside a region's `Ignore`, which is the intended pattern: the fallback answers while the other regions drop the event.
  - **Breaking for tests:** an exploration that passed may fail now. Declare the fallback only where it applies, or give each region that doesn't own the event an `Ignore`; or, where running both is meant, accept it with an `Allow` func over `errors.Is(p.Err, fsmtest.ErrFallback)`.
- **`fsmactor`: the `Runner` is given a `Step`,** the event and the machine as its `Fire` left them, not just the `Work`. An effect that needs the state the step committed, such as a status sent with a delivery, no longer has to wait for `AfterEvent`.
  - **Breaking:** `Runner.Run(ctx, f, w *Work)` is `Run(ctx, f, s *Step)`. Use `s.Work` where `w` was.
  - `Handled` embeds the `Step`, so `h.Event`, `h.Start`, `h.View`, `h.Ctx` and `h.Work` read as before. A `Handled` literal names the `Step`: `fsmactor.Handled[S, E, C]{Step: fsmactor.Step[S, E, C]{Event: ev}, Err: err}`.
- **`fsmactor`: `AfterScope` takes several scopes,** and waits for the work of each.
  - **Breaking:** `AfterScope(scope, fn)` is `AfterScope([]State{scope}, fn)`.

## v0.6.2

### Changed
- **`fsmactor`: an explicit reply waits for its step's effects.**
  - Before, a `Replier` was answered before the `Runner` had the step's other effects, so a caller could see its answer before a delivery the same step emitted had been handed off.
  - Now every answer comes last, after the `Runner` and `AfterEvent`, as a call's default reply already did.
  - A reply is still decided where it was, so `Close` or a held retry can't drop or double it. Only its delivery waits, and the delivery still happens if the `Runner` or `AfterEvent` panics and the owner recovers.
  - A caller can still give up while its step's effects run: `Call`'s ctx bounds the wait, as before.
  - A caller that relied on an early answer, before the step's other effects, waits for them now. A `Runner` effect that waits for something its caller does after `Call` returns would now deadlock.

## v0.6.1

### Changed
- **Errors say more.**
  - `Define`'s route errors name the transition's row, as names needn't be unique.
  - Branch errors number branches from 1, as the diagram and `Taken` do, and name the branch.
  - `ErrAmbiguous` lists the transitions whose guards passed, by row.

  Code that matches error text, rather than using `errors.Is`, may need updating.
- **A `Fire` allocates about a quarter less:** 25 allocations rather than 33, and 40 rather than 58 with a commit hook. States are numbered in document order when compiled, so the engine sorts less.

### Fixed
- **Five documented `Define` rules are now tested:** a choice with children, an unknown `Initial`, a history root, an unknown history `Default`, and a choice's own transitions. All five were already enforced.

## v0.6.0

### Breaking
- **`Observer` is told in structs:** `Microstep(m *fsm.Microstep[State, Event])` and `Dropped(d *fsm.Drop[State, Event])`. In an observer:
  - read `m.Event`, `m.From`, `m.To`, and each `m.Taken[i].Name` where you read the old `transitions`;
  - read `d.Event`, `d.Unhandled` and `d.In`.
- **`Commit` embeds `Microstep`:** `c.Event`, `c.From`, `c.To`, `c.Taken` and `c.Notes` read as before, but a `Commit` literal builds them inside `Microstep: fsm.Microstep{...}`.
- **`Commit.Transitions` is gone:** use the names in `c.Taken`.
- **Spot Start with `c.Start`** (and `Step.Start` in `fsmtest`), not `len(c.Transitions) == 0`. `fsmtest.Step.From` is now the empty snapshot for Start, as `Commit.From` is, not nil.
- **`fsmactor.Post(ctx, ev)` takes no options:** it ignored them. `Durable` is for `Call`.
- **`fsmtest.Exhaust` panics** on an `Exploration` with neither `NewCtx` nor `From`, which explored nothing before.

### Added
- **`fsm.Observers(a, b, ...)`:** tells several observers, each a copy of its own; with none, it's nil.
- **`Microstep.Start`.**
- **`Note.Taken`:** the index in `Taken` of the note's transition, or -1 for an entry or exit action.
- **`fsmtest.Problem.Kind`:** `Fired`, `StartFailed`, `SeedFailed`, `Invariant` or `StepFailed`.
- **`fsmtest.Problem.Seed`:** the seed whose exploration found the problem, or -1 for Start's.
- **`fsmtest.IsCheckFailure`:** an allow func for the owner's own checks (invariant, step, `OnCommit` refusal).
- **`fsmtest.Report.Unvisited(reach)`.**
- **`AssertExhaustive`'s messages** name the configuration reached.

### Changed
- **`fsmtest.Step.Ctx` is a copy,** so a check may change it.
- **`fsmslog`** logs a microstep's notes, and formats nothing when its level is off.

### Fixed
- **`fsmtest`: with several workers, the panic or `t.FailNow` passed to the caller is always the first configuration's.** A worker could claim the first, see another's failure, and skip it.

## v0.5.1

### Fixed
- **`Define` copies the spec.** Before, a `Definition` kept pointers into the caller's `Spec`, so changing the spec after `Define` changed the definition, even into shapes `Define` would have rejected.
- **The commit hook and the observer get snapshots of their own.** Before, they shared one, so a hook that changed its snapshot changed what the observer saw.
- **`fsmactor` no longer deadlocks with a clock that calls back at once.** It used to hold a lock across `Clock.AfterFunc` and `Timer.Stop`, so a fake clock that fired a zero wait before returning, or whose `Stop` waited for a running call, hung the actor.

### Changed
- **`fsmactor`: a `Pending.Stop` now wins whenever it comes before the timer's call reaches the actor,** including after the clock has begun the call. So fewer stale timeouts arrive. One that was already in the mailbox still does, so keep the generation guard (`fsm.Generations`).
  - A test that fakes a stale timeout by firing a stopped timer by hand now sees nothing. Post the stale event directly instead.
- **`fsmtest`: `AssertExhaustive` fails an exploration that `Limit` cut short,** which `Report.Truncated` now reports, a level cut partway included. Set `Exploration.AllowTruncated` where that's expected.
- **`fsmactor`: `Done` waits until the actor is done with its clock,** a timer still being armed when `Close` came included.

### Docs
- A changelog: this file.
- Start's entry actions are given the event passed to `Start`, which may be the zero `Event`, so they must handle it.

## v0.5.0

### Added
- **`Note`:** each of `Commit.Notes` says the region its action belongs to and, for a transition's or a branch's action, the transition.
- **`Observer.Dropped` gets the snapshot** the event was dropped in. `fsmslog` logs its leaves.
- **`fsmtest.Exploration.Step`:** a check given each step's event and effects, Start's included. A failure wraps `ErrStep`.
- **`Exploration.OnCommit`:** the owner's commit hook, run on every explored step and called one at a time across workers.
- **Report counts:** `Report.Configurations` and `Report.Events`.
- **A zero Start event:** Start's event may be the zero `Event`, a nil interface or pointer included. The engine never asks its kind, and `fsmslog` logs it as `none`.

### Breaking
- **`Commit.Notes` is `[]Note`:** read `n.Text` where you read the string.
- **`Observer.Dropped(ev, unhandled, in *Snapshot[State])`:** add the parameter to every `Observer`.
- **`fsmtest.Exploration[State, Event, Ctx, Effect]`:** add the definition's `Effect` type argument.

## v0.4.0

### Added
- **`fsmactor` retry backoff:** `RetryPolicy.Factor` and `Max`.
- **Stoppable timers:** `Work.After` and `Work.Later` return a `*Pending`.
- **`Definition.States()`:** the definition's states, in document order.
- **`Exploration.Workers`:** `fsmtest.Exhaust` explores in parallel, with the same report for any number of workers.

### Changed
- **`Exhaust` runs concurrently by default, on one goroutine per CPU.** Guards, actions, `Clone` and events must not share anything they change. `Workers: 1` restores the old behaviour.

## v0.3.1

v0.3.0 republished, as the module proxy had cached a failed fetch of it. Docs only.

## v0.3.0

### Added
- **Branch fields:** choice branches gain `Name`, `Do` and `Emit`.
- **`Commit.Taken`:** where each transition came from and went, and its branches.
- **`Commit.Notes`** and **`Out.Note`.**
- **`Out.Exited`.**
- **`Generations.Armed`.**
- **`Mermaid()` leaves ignores out;** `ShowIgnores()` draws them.
- **`Exploration.From`** (seeds), **`Invariant`** and **`Observer`**.
- **`fsmactor.Handled`.**

### Breaking
- **`BranchSpec`** gains the `Effect` type parameter.
- **`AfterEvent`** takes `(ctx, *Handled)`.
- **`Out`** gains `Note` and `Exited`: add both to a hand-written `Out`.

## v0.2.0

### Added
- **`fsmactor`:** runs a machine as an actor (`docs/fsmactor.md`). `examples/connsup` is rewritten on it.

## v0.1.1

Exported type parameters use the core's descriptive names. No API or behaviour change.

## v0.1.0

The first version: the engine, `fsmtest`, `fsmslog`, and two worked examples.
