# API prototype

This prototype tries out the API in `docs/design.md` in real Go. Everything compiles, but there is no engine: every library body is a stub.

- `fsm/`: the API: specs, events, named guards and actions, the `View`, `Options`, `Start`, `Definition`, `Machine`, snapshots and errors
- `agent/`: a cut-down slop-bot agent written against it
  - `domain.go`: its types, guards and actions
  - `def.go`: its definition, as a `Spec`
  - `usage_test.go`: the owner's side, and the shape of a test

The agent has three regions (activity, lifecycle and turn), three choices, a deep history, an `Unused` state, internal transitions, static and dynamic effects, and a guard that reads another region through its `View`.

## How the API was chosen

The first round wrote the same agent three ways: a flat builder (`b.State(X, fsm.In(Parent))`), a nested builder where the hierarchy was the indentation, and this table of struct literals. The table was chosen (design decision 9) because every row stands alone. That suits searching and editing, by people and agents alike, and suits large machines. People read the hierarchy from `Mermaid()` and `Describe()` instead.

The round also led to:
- **design decision 10:** a choice's branches are tried in order
- **design decision 11:** guards and actions get a read-only `View`, rather than the context holding the machine's `Is`

## Notes

- **Reading an event's fields.** Events are a sum type, so a guard on `TurnEnded` has to assert the event's type. The `on` helper in `domain.go` narrows a named guard to one event type. The library can't export it with type inference, so the docs should show the pattern instead.
- **History needs its parent to be exited.** `Held` is a sibling of `Running`, which holds the history state, not of the states it interrupts: `Activity{Running{..., RunningH}, Held}`.
- **Receivers use short type parameter names** (`func (m *Machine[S, K, E, C, F])`). The declarations, which godoc shows, use the descriptive names.
