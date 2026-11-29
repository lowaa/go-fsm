package connsup

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/lowaa/go-fsm/fsmtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests drive the machine with no actor, clock or fakes: the effects it
// returns are plain values to compare, which is what the design promises of
// keeping I/O out of the machine.

func startedMachine(t *testing.T, p Policy) *Machine {
	t.Helper()
	m := NewDefinition().New(NewContext(p), nil)
	_, err := m.Start(context.Background(), Start{})
	require.NoError(t, err)
	return m
}

type move struct {
	ev      Event
	to      State
	effects []Effect
}

func play(t *testing.T, m *Machine, moves []move) {
	t.Helper()
	for _, mv := range moves {
		res, err := m.Fire(context.Background(), mv.ev)
		require.NoError(t, err, "%#v", mv.ev)
		assert.Equal(t, []State{mv.to}, m.Configuration(), "after %#v", mv.ev)
		if len(mv.effects) == 0 {
			assert.Empty(t, res.Effects, "after %#v", mv.ev)
		} else {
			assert.Equal(t, mv.effects, res.Effects, "after %#v", mv.ev)
		}
	}
}

func TestMachineScenarios(t *testing.T) {
	p := testPolicy
	p.MaxAttempts = 2
	started := Notify{Status{Phase: PhaseConnecting}}
	dial1 := []Effect{started, Dial{1}, StartTimer{TimerConnect, 5 * time.Second, 1}}
	tests := []struct {
		name  string
		moves []move
	}{
		{"connect, heartbeat, ping, stop", []move{
			{Start{}, Connecting, dial1},
			{Dialled{1}, Healthy, []Effect{
				StopTimer{TimerConnect}, CancelDial{1}, Notify{Status{Phase: PhaseConnected}},
				StartTimer{TimerHeartbeat, 10 * time.Second, 2}}},
			{Timeout{TimerHeartbeat, 2}, Pinging, []Effect{
				StopTimer{TimerHeartbeat}, Ping{Seq: 1, Attempt: 1},
				StartTimer{TimerPingTimeout, 3 * time.Second, 3}}},
			{Pinged{1}, Healthy, []Effect{
				StopTimer{TimerPingTimeout}, CancelPing{1}, StartTimer{TimerHeartbeat, 10 * time.Second, 4}}},
			{Stop{}, Stopped, []Effect{
				StopTimer{TimerHeartbeat}, CloseConn{1, "leaving connected"}, Notify{Status{Phase: PhaseStopped}}}},
		}},
		{"a failed dial waits, then dials again", []move{
			{Start{}, Connecting, dial1},
			{DialFailed{1, errBoom}, Waiting, []Effect{
				StopTimer{TimerConnect}, CancelDial{1}, Notify{Status{PhaseWaiting, 1}},
				StartTimer{TimerBackoff, time.Second, 2}}},
			{Timeout{TimerBackoff, 2}, Connecting, []Effect{
				StopTimer{TimerBackoff}, Notify{Status{PhaseConnecting, 1}}, Dial{2},
				StartTimer{TimerConnect, 5 * time.Second, 3}}},
		}},
		{"the last attempt gives up, and Start tries again", []move{
			{Start{}, Connecting, dial1},
			{Timeout{TimerConnect, 1}, Waiting, []Effect{
				StopTimer{TimerConnect}, CancelDial{1}, Notify{Status{PhaseWaiting, 1}},
				StartTimer{TimerBackoff, time.Second, 2}}},
			{Timeout{TimerBackoff, 2}, Connecting, []Effect{
				StopTimer{TimerBackoff}, Notify{Status{PhaseConnecting, 1}}, Dial{2},
				StartTimer{TimerConnect, 5 * time.Second, 3}}},
			{DialFailed{2, errBoom}, GaveUp, []Effect{
				StopTimer{TimerConnect}, CancelDial{2}, Notify{Status{PhaseGaveUp, 2}}}},
			{Start{}, Connecting, []Effect{
				Notify{Status{PhaseConnecting, 0}}, Dial{3},
				StartTimer{TimerConnect, 5 * time.Second, 4}}},
		}},
		{"a ping failure closes the connection and retries", []move{
			{Start{}, Connecting, dial1},
			{Dialled{1}, Healthy, []Effect{
				StopTimer{TimerConnect}, CancelDial{1}, Notify{Status{Phase: PhaseConnected}},
				StartTimer{TimerHeartbeat, 10 * time.Second, 2}}},
			{Timeout{TimerHeartbeat, 2}, Pinging, []Effect{
				StopTimer{TimerHeartbeat}, Ping{Seq: 1, Attempt: 1},
				StartTimer{TimerPingTimeout, 3 * time.Second, 3}}},
			{PingFailed{1, errBoom}, Waiting, []Effect{
				StopTimer{TimerPingTimeout}, CancelPing{1}, CloseConn{1, "leaving connected"}, Notify{Status{PhaseWaiting, 1}},
				StartTimer{TimerBackoff, time.Second, 4}}},
		}},
		{"stale outcomes change nothing, but a stale connection is closed", []move{
			{Start{}, Connecting, dial1},
			{Dialled{7}, Connecting, []Effect{CloseConn{7, "stale"}}},
			{DialFailed{7, errBoom}, Connecting, nil},
			{Pinged{1}, Connecting, nil},
			{PingFailed{1, errBoom}, Connecting, nil},
			{Timeout{TimerConnect, 99}, Connecting, nil},
			{Timeout{TimerHeartbeat, 1}, Connecting, nil},
			{Start{}, Connecting, nil},
		}},
		{"a connection that arrives after Stop is closed", []move{
			{Start{}, Connecting, dial1},
			{Stop{}, Stopped, []Effect{StopTimer{TimerConnect}, CancelDial{1}, Notify{Status{Phase: PhaseStopped}}}},
			{Dialled{1}, Stopped, []Effect{CloseConn{1, "stale"}}},
			{Timeout{TimerConnect, 1}, Stopped, nil},
			{Stop{}, Stopped, nil},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := NewDefinition().New(NewContext(p), nil)
			res, err := m.Start(context.Background(), Start{})
			require.NoError(t, err)
			assert.Equal(t, []Effect{Notify{Status{Phase: PhaseStopped}}}, res.Effects)
			play(t, m, tc.moves)
		})
	}
}

func TestBackoffDoublesUpToTheCap(t *testing.T) {
	p := testPolicy
	p.MaxAttempts = 10
	m := startedMachine(t, p)
	_, err := m.Fire(context.Background(), Start{})
	require.NoError(t, err)

	var waits []time.Duration
	for attempt := 1; attempt <= 6; attempt++ {
		res, err := m.Fire(context.Background(), DialFailed{Attempt: attempt})
		require.NoError(t, err)
		timer := armed(t, res.Effects, TimerBackoff)
		waits = append(waits, timer.After)
		_, err = m.Fire(context.Background(), Timeout{TimerBackoff, timer.Gen})
		require.NoError(t, err)
	}
	s := time.Second
	assert.Equal(t, []time.Duration{s, 2 * s, 4 * s, 4 * s, 4 * s, 4 * s}, waits)
}

func armed(t *testing.T, effects []Effect, name TimerName) StartTimer {
	t.Helper()
	for _, f := range effects {
		if st, ok := f.(StartTimer); ok && st.Name == name {
			return st
		}
	}
	require.Failf(t, "no timer", "%s not started by %v", name, effects)
	return StartTimer{}
}

func TestGuardsCountFailuresBeforeTheirOwnAction(t *testing.T) {
	// MaxAttempts is the number of dials, so the choice, which sees the count
	// from before the failing dial is recorded, gives up on the last one.
	for _, max := range []int{1, 2, 3} {
		p := testPolicy
		p.MaxAttempts = max
		m := startedMachine(t, p)
		_, err := m.Fire(context.Background(), Start{})
		require.NoError(t, err)
		for attempt := 1; attempt < max; attempt++ {
			_, err = m.Fire(context.Background(), DialFailed{Attempt: attempt})
			require.NoError(t, err)
			require.True(t, m.Is(Waiting), "max %d, attempt %d", max, attempt)
			_, err = m.Fire(context.Background(), Timeout{TimerBackoff, genOf(m.Context(), TimerBackoff)})
			require.NoError(t, err)
		}
		_, err = m.Fire(context.Background(), DialFailed{Attempt: max})
		require.NoError(t, err)
		assert.True(t, m.Is(GaveUp), "max %d", max)
	}
}

// genOf is the armed generation of a timer.
func genOf(c *Context, name TimerName) int {
	gen, _ := c.Timers.Gen(name)
	return gen
}

func populated() *Context {
	c := &Context{
		Policy: testPolicy, Attempt: 3, Seq: 2, Failures: 1,
	}
	c.Timers.Arm(TimerConnect)
	c.Timers.Arm(TimerHeartbeat)
	return c
}

func TestContextCloneIsDeep(t *testing.T) {
	fsmtest.AssertDeepClone(t, populated())
}

func TestEveryEventIsHandledInEveryConfiguration(t *testing.T) {
	// Every kind is fired in both its current and its stale form, in every
	// configuration reached. No problem is allowed: an event that a state
	// has no use for is declared Ignore, so a missing handler can't hide in
	// an allow list. (fsmtest.IsUnhandled would be the allow func.)
	//
	// Outcomes and timeouts are current only when their attempt, sequence
	// number or generation matches the context, so they're derived from it.
	// The failure count decides between retrying and giving up, so it's part
	// of the key; the attempt and generations only ever grow, so they aren't.
	fsmtest.AssertExhaustive(t, NewDefinition(), &fsmtest.Exploration[State, Event, *Context]{
		NewCtx:    func() *Context { return NewContext(testPolicy) },
		Key:       func(c *Context) string { return strconv.Itoa(c.Failures) },
		Start:     Start{},
		Events:    []Event{Start{}, Stop{}},
		EventsFor: currentAndStale,
		Reach:     []State{Stopped, Connecting, Waiting, Healthy, Pinging, GaveUp},
	})
}

func currentAndStale(c *Context) []Event {
	var events []Event
	for _, a := range []int{c.Attempt, c.Attempt - 1} {
		events = append(events, Dialled{a}, DialFailed{a, errBoom})
	}
	for _, n := range []int{c.Seq, c.Seq - 1} {
		events = append(events, Pinged{n}, PingFailed{n, errBoom})
	}
	for _, name := range []TimerName{TimerConnect, TimerBackoff, TimerHeartbeat, TimerPingTimeout} {
		gen, _ := c.Timers.Gen(name) // a timer that isn't armed has no current generation: 0 is stale too
		events = append(events, Timeout{name, gen}, Timeout{name, gen - 1})
	}
	return events
}

func TestDefinitionDescribesTheSupervisor(t *testing.T) {
	d := NewDefinition().Describe()
	for _, want := range []string{"Connecting (leaf)", "Retry (choice)", "Connected (composite)", "1. attempts used up -> GaveUp"} {
		assert.Contains(t, d, want)
	}
}
