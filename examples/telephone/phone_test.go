package telephone

import (
	"context"
	"testing"
	"time"

	"github.com/lowaa/go-statechart"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newPhone(t *testing.T) *Phone {
	t.Helper()
	p, err := New(context.Background())
	require.NoError(t, err)
	return p
}

// play fires the events in turn and returns the effects of the last one.
func play(t *testing.T, p *Phone, events ...Event) []Effect {
	t.Helper()
	var last []Effect
	for _, ev := range events {
		var err error
		last, err = p.Handle(context.Background(), ev)
		require.NoError(t, err, "%T", ev)
	}
	return last
}

func digits(number string) []Event {
	evs := make([]Event, 0, len(number))
	for _, d := range number {
		evs = append(evs, Digit{D: d})
	}
	return evs
}

func seq(parts ...any) []Event {
	var evs []Event
	for _, p := range parts {
		switch v := p.(type) {
		case Event:
			evs = append(evs, v)
		case []Event:
			evs = append(evs, v...)
		case string:
			evs = append(evs, digits(v)...)
		}
	}
	return evs
}

var silence = Tone{Kind: ToneSilence}

func TestScenarios(t *testing.T) {
	const number = "5551234"
	tests := []struct {
		name   string
		events []Event
		state  State
		last   []Effect // the effects of the final event
	}{
		{"lifting the receiver gives dial tone", seq(OffHook{}), DialTone,
			[]Effect{Tone{Kind: ToneDial}, StartTimer{After: DialTimeout}}},
		{"the first digit ends the dial tone", seq(OffHook{}, "5"), Dialing,
			[]Effect{silence, StopTimer{}, StartTimer{After: DialTimeout}}},
		{"an answered call", seq(OffHook{}, number, Routed{}, Answered{}), Talking,
			[]Effect{silence, Connect{}}},
		{"a busy number", seq(OffHook{}, number, Busy{}), BusyTone,
			[]Effect{Tone{Kind: ToneBusy}}},
		{"a number not in service", seq(OffHook{}, number, NoSuchNumber{}), Recording,
			[]Effect{Announce{Message: MessageNotInService}}},
		{"a number the phone knows is invalid never reaches the exchange", seq(OffHook{}, "1234567"), Recording,
			[]Effect{StopTimer{}, Announce{Message: MessageNotInService}}},
		{"a star in the number is invalid", seq(OffHook{}, "555123*"), Recording,
			[]Effect{StopTimer{}, Announce{Message: MessageNotInService}}},
		{"an incoming call rings the bell", seq(Incoming{From: "alice"}), Ringing,
			[]Effect{Bell{On: true}}},
		{"an incoming call answered", seq(Incoming{From: "alice"}, OffHook{}), Talking,
			[]Effect{Bell{On: false}, Connect{}}},
		{"an incoming call abandoned", seq(Incoming{From: "alice"}, CallerGone{}), Idle,
			[]Effect{Bell{On: false}}},
		{"hanging up while on dial tone", seq(OffHook{}, OnHook{}), Idle,
			[]Effect{silence, StopTimer{}}},
		{"hanging up mid-dial", seq(OffHook{}, "555", OnHook{}), Idle,
			[]Effect{StopTimer{}}},
		{"hanging up while ringing the far end", seq(OffHook{}, number, Routed{}, OnHook{}), Idle,
			[]Effect{silence}},
		{"hanging up while talking closes the voice path", seq(OffHook{}, number, Routed{}, Answered{}, OnHook{}), Idle,
			[]Effect{Disconnect{}}},
		{"the far end hanging up", seq(OffHook{}, number, Routed{}, Answered{}, RemoteHangUp{}), Disconnected,
			[]Effect{Disconnect{}, Tone{Kind: ToneBusy}}},
		{"the dial tone timing out", seq(OffHook{}, Timeout{}), Warble,
			[]Effect{silence, StopTimer{}, Tone{Kind: ToneWarble}}},
		{"dialling timing out", seq(OffHook{}, "555", Timeout{}), Warble,
			[]Effect{StopTimer{}, Tone{Kind: ToneWarble}}},
		{"hanging up from the warble", seq(OffHook{}, Timeout{}, OnHook{}), Idle,
			[]Effect{silence}},
		{"digits while talking are ignored", seq(OffHook{}, number, Routed{}, Answered{}, "999"), Talking, nil},
		{"digits while on hook are ignored", seq("5"), Idle, nil},
		{"a call while off hook is ignored", seq(OffHook{}, Incoming{From: "bob"}), DialTone, nil},
		{"a second call while ringing is ignored", seq(Incoming{From: "alice"}, Incoming{From: "bob"}), Ringing, nil},
		{"a key that isn't on the dial is ignored", seq(OffHook{}, Digit{D: 'x'}), DialTone, nil},
		{"a late outcome after hanging up is ignored", seq(OffHook{}, number, OnHook{}, Routed{}), Idle, nil},
		{"a late timeout when on hook is ignored", seq(Timeout{}), Idle, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newPhone(t)
			got := play(t, p, tt.events...)
			assert.Equal(t, tt.state, p.State())
			assert.Equal(t, tt.last, got)
		})
	}
}

func TestDialling(t *testing.T) {
	p := newPhone(t)
	play(t, p, OffHook{})
	play(t, p, digits("555123")...)
	assert.Equal(t, Dialing, p.State(), "six digits is not a number yet")
	assert.Equal(t, "555123", p.Dialled())

	effects := play(t, p, Digit{D: '4'})
	assert.Equal(t, Connecting, p.State())
	assert.Equal(t, "5551234", p.Dialled())
	assert.Contains(t, effects, Route{Number: "5551234"})
}

func TestIncomingRemembersTheCaller(t *testing.T) {
	p := newPhone(t)
	play(t, p, Incoming{From: "alice"})
	assert.Equal(t, "alice", p.Caller())
	play(t, p, CallerGone{})
	assert.Empty(t, p.Caller())
}

func TestFullCallEffectsInOrder(t *testing.T) {
	p := newPhone(t)
	steps := []struct {
		ev   Event
		want []Effect
	}{
		{OffHook{}, []Effect{Tone{Kind: ToneDial}, StartTimer{After: DialTimeout}}},
		{Digit{D: '5'}, []Effect{silence, StopTimer{}, StartTimer{After: DialTimeout}}},
		// Each digit restarts the dial timer.
		{Digit{D: '5'}, []Effect{StopTimer{}, StartTimer{After: DialTimeout}}},
		{Digit{D: '5'}, []Effect{StopTimer{}, StartTimer{After: DialTimeout}}},
		{Digit{D: '1'}, []Effect{StopTimer{}, StartTimer{After: DialTimeout}}},
		{Digit{D: '2'}, []Effect{StopTimer{}, StartTimer{After: DialTimeout}}},
		{Digit{D: '3'}, []Effect{StopTimer{}, StartTimer{After: DialTimeout}}},
		// The exit actions run before the number goes out, which is an entry
		// action of Connecting, so the timer is stopped first.
		{Digit{D: '4'}, []Effect{StopTimer{}, Route{Number: "5551234"}}},
		{Routed{}, []Effect{Tone{Kind: ToneRingBack}}},
		{Answered{}, []Effect{silence, Connect{}}},
		{OnHook{}, []Effect{Disconnect{}}},
	}
	for _, s := range steps {
		got, err := p.Handle(context.Background(), s.ev)
		require.NoError(t, err)
		assert.Equal(t, s.want, got, "%T %v", s.ev, s.ev)
	}
	assert.Equal(t, Idle, p.State())
	assert.Empty(t, p.Dialled(), "hanging up forgets the number")
}

func TestHandsetBubblesHangUp(t *testing.T) {
	for _, s := range []State{DialTone, Dialing, Connecting, RingBack, Talking, BusyTone, Recording, Disconnected, Warble} {
		p := newPhone(t)
		play(t, p, OffHook{})
		assert.True(t, p.Is(Handset))
		reach(t, p, s)
		require.Equal(t, s, p.State())
		play(t, p, OnHook{})
		assert.Equal(t, Idle, p.State(), "from %v", s)
		assert.False(t, p.Is(Handset))
	}
}

// reach drives an off-hook phone to s.
func reach(t *testing.T, p *Phone, s State) {
	t.Helper()
	routes := map[State][]Event{
		DialTone:     nil,
		Dialing:      seq("555"),
		Connecting:   seq("5551234"),
		RingBack:     seq("5551234", Routed{}),
		Talking:      seq("5551234", Routed{}, Answered{}),
		BusyTone:     seq("5551234", Busy{}),
		Recording:    seq("5551234", NoSuchNumber{}),
		Disconnected: seq("5551234", Routed{}, Answered{}, RemoteHangUp{}),
		Warble:       seq(Timeout{}),
	}
	play(t, p, routes[s]...)
}

func TestStringers(t *testing.T) {
	assert.Equal(t, "Talking", Talking.String())
	assert.Equal(t, "State(99)", State(99).String())
	assert.Equal(t, "Digit", KindDigit.String())
	assert.Equal(t, "busy", ToneBusy.String())
}

// timerOwner is what a real owner does with the dial timer's effects, on
// virtual time: it keeps one deadline, and delivers Timeout when it is due.
type timerOwner struct {
	t        *testing.T
	p        *Phone
	now      time.Duration
	deadline *time.Duration
}

func (o *timerOwner) handle(ev Event) {
	o.t.Helper()
	effects, err := o.p.Handle(context.Background(), ev)
	require.NoError(o.t, err)
	for _, e := range effects {
		switch e := e.(type) {
		case StartTimer:
			d := o.now + e.After
			o.deadline = &d
		case StopTimer:
			o.deadline = nil
		}
	}
}

// advance moves time on, delivering Timeout if the timer falls due.
func (o *timerOwner) advance(d time.Duration) {
	o.t.Helper()
	o.now += d
	if o.deadline != nil && *o.deadline <= o.now {
		o.deadline = nil
		o.handle(Timeout{})
	}
}

func TestDialTimerRestartsWithEachDigit(t *testing.T) {
	o := &timerOwner{t: t, p: newPhone(t)}
	o.handle(OffHook{})
	o.advance(DialTimeout - time.Second)

	// Each pause is shorter than the timeout, but six of them are longer.
	for _, d := range digits("555123") {
		o.handle(d)
		o.advance(DialTimeout - time.Second)
		require.Equal(t, Dialing, o.p.State(), "after %q", o.p.Dialled())
	}
	assert.Greater(t, o.now, DialTimeout)

	o.advance(time.Second)
	assert.Equal(t, Warble, o.p.State(), "a pause of DialTimeout warbles")
}

type unknownEvent struct{}

func (unknownEvent) Kind() Kind { return Kind(99) }

func TestHandleReportsAnUnhandledEvent(t *testing.T) {
	p := newPhone(t)
	effects, err := p.Handle(context.Background(), unknownEvent{})
	require.ErrorIs(t, err, statechart.ErrUnhandled)
	assert.Empty(t, effects)
	assert.Equal(t, Idle, p.State())
}
