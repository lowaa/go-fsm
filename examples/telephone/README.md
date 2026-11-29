# Telephone

A classic POTS telephone line, as a [go-fsm](../../README.md) statechart. It
shows, in one small machine, most of what the library does.

The phone is pure. `Phone.Handle(ctx, event)` returns the *effects* the phone
asks for (play a tone, ring the bell, route a number) and never performs them.
Its owner does, and reports what happened as the next event. The command-line
simulation in [`cmd/telephone`](cmd/telephone) is that owner, with a make-believe
exchange.

```
go run ./examples/telephone/cmd/telephone
```

Commands: `lift`, `hang`, `dial 5551234`, `ring alice`, `answer`,
`hangup-remote`, `wait` (the dial timer fires), `help`, `quit`.

## The statechart

<!-- diagram:start -->
```mermaid
stateDiagram-v2
    state Line {
        [*] --> Idle
        Idle
        Ringing
        state Handset {
            [*] --> DialTone
            DialTone
            Dialing
            state Dispatch <<choice>>
            Connecting
            RingBack
            Talking
            BusyTone
            Recording
            Disconnected
            Warble
        }
    }
    Line --> Line : Routed (ignore)
    Line --> Line : Busy (ignore)
    Line --> Line : NoSuchNumber (ignore)
    Line --> Line : Answered (ignore)
    Line --> Line : RemoteHangUp (ignore)
    Line --> Line : Timeout (ignore)
    Idle --> Handset : OffHook
    Idle --> Ringing : Incoming / remember the caller
    Ringing --> Talking : OffHook
    Ringing --> Idle : CallerGone
    Idle --> Idle : OnHook (ignore)
    Idle --> Idle : Digit (ignore)
    Idle --> Idle : CallerGone (ignore)
    Ringing --> Ringing : OnHook (ignore)
    Ringing --> Ringing : Digit (ignore)
    Ringing --> Ringing : Incoming (ignore)
    Handset --> Idle : OnHook
    Handset --> Handset : OffHook (ignore)
    Handset --> Handset : Digit (ignore)
    Handset --> Handset : Incoming (ignore)
    Handset --> Handset : CallerGone (ignore)
    Talking --> Disconnected : RemoteHangUp
    DialTone --> Dialing : Digit [is a key on the dial] / append the digit
    DialTone --> DialTone : Digit (ignore) [else]
    DialTone --> Warble : Timeout
    Dialing --> Dispatch : Digit [completes the number] / append the digit, route the number
    Dialing --> Dialing : Digit (internal) [adds to an incomplete number] / append the digit
    Dialing --> Dialing : Digit (ignore) [else]
    Dialing --> Warble : Timeout
    Connecting --> RingBack : Routed
    Connecting --> BusyTone : Busy
    Connecting --> Recording : NoSuchNumber
    RingBack --> Talking : Answered
    Dispatch --> Connecting : 1. number is valid
    Dispatch --> Recording : 2. else
```
<!-- diagram:end -->

`Handset` is the composite that holds every state with the receiver off its
hook, so hanging up is one transition, `OnHook`, declared on it. Whichever state
the phone is in, the event bubbles up to it.

## What to look at

- **Moore and Mealy together.** Tones are entry and exit actions on the states
  that make them, so a tone stops however the state is left. Routing is an
  action on the transition that completes the number.
- **A choice as a junction.** Dialling the seventh digit goes to the `Dispatch`
  choice, which sends a valid number to `Connecting` and anything else straight
  to `Recording`. A choice's guards run *before* the transition's actions, so
  the digit that completes the number is not in the context yet: the guard
  judges the context's digits plus the event's digit.
- **Internal transitions.** Each digit before the last only appends to the
  context: no exit, no entry, the dial timer undisturbed.
- **Timers as effects.** `DialTone` and `Dialing` emit `StartTimer` on entry
  and `StopTimer` on exit. The machine has no clock: the owner fires `Timeout`.
- **Deliberate silence.** Events that make no sense in a state, such as a digit
  while talking, or a call arriving while off hook, are `Ignore`d, not left
  unhandled, so `fsmtest.AssertExhaustive` passes with no allowances.
- **Named guards.** Each guard has a name (`completes the number`, `is a key on
  the dial`) so the diagram and `Describe()` can show it.

## Tests

`go test ./examples/telephone/...` runs scenario tests, `fsmtest` checks (deep
clone of the context, every event handled in every configuration) and a
golden-file transcript of a CLI session. Two flags rewrite what the code
generates:

```
go test ./examples/telephone -update                # the diagram above
go test ./examples/telephone/cmd/telephone -update  # testdata/session.golden
```
