// Package telephone is a classic POTS telephone line, built on go-statechart:
// on hook, ringing, dial tone, dialling, ring-back, busy, talking, the "not
// in service" recording and the off-hook warble.
//
// The phone never does I/O. Handling an event returns the effects the phone
// asks of the exchange and the handset (play a tone, ring the bell, route a
// number); whoever owns the phone performs them and reports the outcomes
// back as events.
package telephone

import (
	"fmt"
	"slices"
	"time"
)

// NumberLength is how many digits make a complete local number.
const NumberLength = 7

// DialTimeout is how long the phone waits for the next key before it gives
// up and warbles. The owner runs the timer: the phone only asks for it.
const DialTimeout = 15 * time.Second

// MessageNotInService is the recording played for a number that can't be
// reached.
const MessageNotInService = "the number you have dialled is not in service"

// State identifies a state. The zero value is reserved, as statechart.Define needs.
type State int

// The states. Handset is every state in which the receiver is off its hook,
// so that hanging up is declared once, on it.
const (
	Line State = iota + 1
	Idle
	Ringing
	Handset
	DialTone
	Dialing
	Dispatch
	Connecting
	RingBack
	Talking
	BusyTone
	Recording
	Disconnected
	Warble
)

var stateNames = map[State]string{
	Line: "Line", Idle: "Idle", Ringing: "Ringing", Handset: "Handset",
	DialTone: "DialTone", Dialing: "Dialing", Dispatch: "Dispatch",
	Connecting: "Connecting", RingBack: "RingBack", Talking: "Talking",
	BusyTone: "BusyTone", Recording: "Recording", Disconnected: "Disconnected",
	Warble: "Warble",
}

func (s State) String() string { return nameOf(stateNames, s, "State") }

// Kind is an event's kind, which transitions match on.
type Kind int

// The event kinds, one per event type.
const (
	KindOffHook Kind = iota + 1
	KindOnHook
	KindDigit
	KindIncoming
	KindCallerGone
	KindRouted
	KindBusy
	KindNoSuchNumber
	KindAnswered
	KindRemoteHangUp
	KindTimeout
)

var kindNames = map[Kind]string{
	KindOffHook: "OffHook", KindOnHook: "OnHook", KindDigit: "Digit",
	KindIncoming: "Incoming", KindCallerGone: "CallerGone", KindRouted: "Routed",
	KindBusy: "Busy", KindNoSuchNumber: "NoSuchNumber", KindAnswered: "Answered",
	KindRemoteHangUp: "RemoteHangUp", KindTimeout: "Timeout",
}

func (k Kind) String() string { return nameOf(kindNames, k, "Kind") }

func nameOf[T ~int](names map[T]string, v T, typ string) string {
	if n, ok := names[v]; ok {
		return n
	}
	return fmt.Sprintf("%s(%d)", typ, int(v))
}

// ToneKind is a sound the handset can play.
type ToneKind int

// The tones.
const (
	ToneDial ToneKind = iota + 1
	ToneRingBack
	ToneBusy
	ToneWarble
	ToneSilence
)

var toneNames = map[ToneKind]string{
	ToneDial: "dial", ToneRingBack: "ring-back", ToneBusy: "busy",
	ToneWarble: "warble", ToneSilence: "silence",
}

func (k ToneKind) String() string { return nameOf(toneNames, k, "ToneKind") }

// Event is something that happens to the phone: the user's hands, or the
// exchange's reports.
type Event interface{ Kind() Kind }

type (
	// OffHook is the receiver being lifted.
	OffHook struct{}
	// OnHook is the receiver being put down.
	OnHook struct{}
	// Digit is a key pressed, or a pulse train dialled: '0'-'9', '*' or '#'.
	Digit struct{ D rune }
	// Incoming is the exchange announcing a call from From.
	Incoming struct{ From string }
	// CallerGone is the caller giving up before the phone was answered.
	CallerGone struct{}
	// Routed is the exchange reporting that the number is ringing.
	Routed struct{}
	// Busy is the exchange reporting that the number is engaged.
	Busy struct{}
	// NoSuchNumber is the exchange reporting that the number isn't in service.
	NoSuchNumber struct{}
	// Answered is the far end picking up.
	Answered struct{}
	// RemoteHangUp is the far end putting its receiver down mid-call.
	RemoteHangUp struct{}
	// Timeout is the owner's timer, started by StartTimer, firing.
	Timeout struct{}
)

// Kind implements Event.
func (OffHook) Kind() Kind { return KindOffHook }

// Kind implements Event.
func (OnHook) Kind() Kind { return KindOnHook }

// Kind implements Event.
func (Digit) Kind() Kind { return KindDigit }

// Kind implements Event.
func (Incoming) Kind() Kind { return KindIncoming }

// Kind implements Event.
func (CallerGone) Kind() Kind { return KindCallerGone }

// Kind implements Event.
func (Routed) Kind() Kind { return KindRouted }

// Kind implements Event.
func (Busy) Kind() Kind { return KindBusy }

// Kind implements Event.
func (NoSuchNumber) Kind() Kind { return KindNoSuchNumber }

// Kind implements Event.
func (Answered) Kind() Kind { return KindAnswered }

// Kind implements Event.
func (RemoteHangUp) Kind() Kind { return KindRemoteHangUp }

// Kind implements Event.
func (Timeout) Kind() Kind { return KindTimeout }

// Effect is something the phone asks its owner to do. The machine only
// returns them.
type Effect interface{ effect() }

type (
	// Tone asks the handset to play a tone.
	Tone struct{ Kind ToneKind }
	// Bell asks the ringer to start or stop.
	Bell struct{ On bool }
	// Route asks the exchange to find Number. It answers with Routed, Busy
	// or NoSuchNumber.
	Route struct{ Number string }
	// Connect opens the voice path.
	Connect struct{}
	// Disconnect closes the voice path.
	Disconnect struct{}
	// Announce asks the handset to play a recorded message.
	Announce struct{ Message string }
	// StartTimer asks the owner to fire Timeout after After.
	StartTimer struct{ After time.Duration }
	// StopTimer cancels the timer.
	StopTimer struct{}
)

func (Tone) effect()       {}
func (Bell) effect()       {}
func (Route) effect()      {}
func (Connect) effect()    {}
func (Disconnect) effect() {}
func (Announce) effect()   {}
func (StartTimer) effect() {}
func (StopTimer) effect()  {}

// Ctx is the phone's data: what has been dialled and who is calling.
type Ctx struct {
	Digits []rune
	Caller string
}

// Clone returns a deep copy, as statechart requires: actions change a clone.
func (c *Ctx) Clone() *Ctx {
	return &Ctx{Digits: slices.Clone(c.Digits), Caller: c.Caller}
}
