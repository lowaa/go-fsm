package telephone

import (
	"context"
	"slices"
	"sync"

	"github.com/lowaa/go-statechart"
)

type (
	spec       = statechart.Spec[State, Kind, Event, *Ctx, Effect]
	stateSpec  = statechart.StateSpec[State, Event, *Ctx, Effect]
	transition = statechart.TransitionSpec[State, Kind, Event, *Ctx, Effect]
	branch     = statechart.BranchSpec[State, Event, *Ctx, Effect]
	guard      = statechart.Guard[State, Event, *Ctx]
	action     = statechart.Action[State, Event, *Ctx, Effect]
	view       = statechart.View[State]
	out        = statechart.Out[State, Event, Effect]

	definition = statechart.Definition[State, Kind, Event, *Ctx, Effect]
	machine    = statechart.Machine[State, Kind, Event, *Ctx, Effect]
)

// Definition is the phone's statechart. It is built once and shared.
var Definition = sync.OnceValues(func() (*definition, error) {
	return statechart.Define(&spec{
		Root:        Line,
		States:      states(),
		Transitions: transitions(),
	})
})

// Moore actions (entry and exit) carry the tones: whatever is playing is a
// property of the state the phone is in, however it got there. Mealy actions
// (on a transition) carry what is particular to the move, such as appending
// the digit just dialled.
func states() []stateSpec {
	return []stateSpec{
		{ID: Line, Type: statechart.Composite, Initial: Idle},
		{ID: Idle, Parent: Line, Entry: []action{forgetCall}},
		{ID: Ringing, Parent: Line, Entry: []action{bell(true)}, Exit: []action{bell(false)}},
		{ID: Handset, Parent: Line, Type: statechart.Composite, Initial: DialTone},

		{ID: DialTone, Parent: Handset,
			Entry: []action{tone(ToneDial), startTimer}, Exit: []action{tone(ToneSilence), stopTimer}},
		{ID: Dialing, Parent: Handset, Entry: []action{startTimer}, Exit: []action{stopTimer}},
		{ID: Dispatch, Parent: Handset, Type: statechart.Choice, Branches: []branch{
			{When: numberIsValid, To: Connecting},
			{To: Recording},
		}},
		// Routing is what entering Connecting means, so it is a Moore action,
		// however the state is reached. Entry actions run after the
		// transition's, so the context already holds the whole number.
		{ID: Connecting, Parent: Handset, Entry: []action{route}},
		{ID: RingBack, Parent: Handset, Entry: []action{tone(ToneRingBack)}, Exit: []action{tone(ToneSilence)}},
		// The voice path is open exactly while Talking is active, so it is
		// closed whichever way the call ends: hang up, or the far end going.
		{ID: Talking, Parent: Handset, Entry: []action{connect}, Exit: []action{disconnect}},
		{ID: BusyTone, Parent: Handset, Entry: []action{tone(ToneBusy)}, Exit: []action{tone(ToneSilence)}},
		{ID: Recording, Parent: Handset, Entry: []action{announceNotInService}, Exit: []action{tone(ToneSilence)}},
		{ID: Disconnected, Parent: Handset, Entry: []action{tone(ToneBusy)}, Exit: []action{tone(ToneSilence)}},
		{ID: Warble, Parent: Handset, Entry: []action{tone(ToneWarble)}, Exit: []action{tone(ToneSilence)}},
	}
}

func transitions() []transition {
	return slices.Concat(
		onTheLine(),
		whileOnHook(),
		whileOffHook(),
		dialling(),
		afterDialling(),
	)
}

// onTheLine drops the exchange's reports and the timer when they arrive in a
// state that has no use for them. They are late, not wrong: a number can be
// routed just as the user hangs up. States that care handle them first.
func onTheLine() []transition {
	return ignoring(Line, KindRouted, KindBusy, KindNoSuchNumber, KindAnswered, KindRemoteHangUp, KindTimeout)
}

func whileOnHook() []transition {
	return slices.Concat([]transition{
		{From: Idle, On: KindOffHook, To: Handset},
		{From: Idle, On: KindIncoming, To: Ringing, Do: []action{rememberCaller}},
		{From: Ringing, On: KindOffHook, To: Talking}, // answering the call
		{From: Ringing, On: KindCallerGone, To: Idle},
	},
		ignoring(Idle, KindOnHook, KindDigit, KindCallerGone),
		// A second caller never reaches a ringing phone: the exchange gives
		// them a busy signal. If it did, the first call would keep ringing.
		ignoring(Ringing, KindOnHook, KindDigit, KindIncoming),
	)
}

// whileOffHook is hanging up, from anywhere the receiver is off its hook.
// Inner states have no OnHook of their own, so it bubbles up to Handset.
func whileOffHook() []transition {
	return slices.Concat([]transition{
		{From: Handset, On: KindOnHook, To: Idle},
	},
		// Digits are only meaningful while dialling, and a call arriving now
		// is the exchange's to turn away, so all of these are dropped.
		ignoring(Handset, KindOffHook, KindDigit, KindIncoming, KindCallerGone),
		[]transition{
			{From: Talking, On: KindRemoteHangUp, To: Disconnected},
		},
	)
}

func dialling() []transition {
	return []transition{
		{From: DialTone, On: KindDigit, When: isKey, To: Dialing, Do: []action{appendDigit}},
		{From: DialTone, On: KindDigit, Else: true, Type: statechart.Ignore},
		{From: DialTone, On: KindTimeout, To: Warble},

		{From: Dialing, On: KindDigit, When: completesNumber, To: Dispatch, Do: []action{appendDigit}},
		// DialTimeout is how long the phone waits for the next key, so each
		// digit restarts the timer: Reenter runs Dialing's exit and entry.
		{From: Dialing, On: KindDigit, When: addsDigit, Type: statechart.Reenter, Do: []action{appendDigit}},
		{From: Dialing, On: KindDigit, Else: true, Type: statechart.Ignore},
		{From: Dialing, On: KindTimeout, To: Warble},
	}
}

func afterDialling() []transition {
	return []transition{
		{From: Connecting, On: KindRouted, To: RingBack},
		{From: Connecting, On: KindBusy, To: BusyTone},
		{From: Connecting, On: KindNoSuchNumber, To: Recording},
		{From: RingBack, On: KindAnswered, To: Talking},
	}
}

func ignoring(from State, kinds ...Kind) []transition {
	rows := make([]transition, len(kinds))
	for i, k := range kinds {
		rows[i] = transition{From: from, On: k, Type: statechart.Ignore}
	}
	return rows
}

// validNumber is what the phone itself can tell about a number: a local
// number has NumberLength digits and its first isn't 0 or 1, which are for
// the operator and long distance. Whether anyone has that number is the
// exchange's business.
func validNumber(digits []rune) bool {
	if len(digits) != NumberLength || digits[0] < '2' {
		return false
	}
	return !slices.ContainsFunc(digits, func(d rune) bool { return d < '0' || d > '9' })
}

func isDialable(d rune) bool { return d >= '0' && d <= '9' || d == '*' || d == '#' }

// onDigit narrows a guard to a Digit event: any other event fails it.
func onDigit(name string, f func(c *Ctx, d rune) bool) guard {
	return guard{Name: name, Fn: func(c *Ctx, ev Event, _ view) bool {
		d, ok := ev.(Digit)
		return ok && f(c, d.D)
	}}
}

var (
	isKey = onDigit("is a key on the dial", func(_ *Ctx, d rune) bool { return isDialable(d) })

	completesNumber = onDigit("completes the number", func(c *Ctx, d rune) bool {
		return isDialable(d) && len(c.Digits)+1 == NumberLength
	})

	addsDigit = onDigit("adds to an incomplete number", func(c *Ctx, d rune) bool {
		return isDialable(d) && len(c.Digits)+1 < NumberLength
	})

	// A choice is a junction: its guards run before the transition's actions,
	// so the context still lacks the digit that completes the number. The
	// number being judged is therefore the context's digits plus the event's.
	// Judging c.Digits alone would see six digits and send every call to the
	// recording.
	numberIsValid = onDigit("number is valid", func(c *Ctx, d rune) bool {
		return validNumber(slices.Concat(c.Digits, []rune{d}))
	})
)

func emit(name string, effects ...Effect) action {
	return action{Name: name, Fn: func(_ context.Context, _ *Ctx, _ Event, o out) {
		for _, e := range effects {
			o.Emit(e)
		}
	}}
}

var (
	startTimer = emit("start the dial timer", StartTimer{After: DialTimeout})
	stopTimer  = emit("stop the dial timer", StopTimer{})
	connect    = emit("open the voice path", Connect{})
	disconnect = emit("close the voice path", Disconnect{})

	announceNotInService = emit("announce not in service", Announce{Message: MessageNotInService})
)

func tone(k ToneKind) action { return emit("tone: "+k.String(), Tone{Kind: k}) }

func bell(on bool) action {
	if on {
		return emit("start the bell", Bell{On: true})
	}
	return emit("stop the bell", Bell{On: false})
}

var forgetCall = action{Name: "forget the last call", Fn: func(_ context.Context, c *Ctx, _ Event, _ out) {
	c.Digits, c.Caller = nil, ""
}}

var rememberCaller = action{Name: "remember the caller", Fn: func(_ context.Context, c *Ctx, ev Event, _ out) {
	if in, ok := ev.(Incoming); ok {
		c.Caller = in.From
	}
}}

var appendDigit = action{Name: "append the digit", Fn: func(_ context.Context, c *Ctx, ev Event, _ out) {
	if d, ok := ev.(Digit); ok {
		c.Digits = append(c.Digits, d.D)
	}
}}

// route runs on entering Connecting, after the transition's actions, so the
// context holds the whole number. Only a valid number gets past the Dispatch
// choice, so the number needs no second check here.
var route = action{Name: "route the number", Fn: func(_ context.Context, c *Ctx, _ Event, o out) {
	o.Emit(Route{Number: string(c.Digits)})
}}
