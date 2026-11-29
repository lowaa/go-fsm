package connsup

import (
	"context"
	"sync"
	"time"

	"github.com/lowaa/go-fsm"
)

type (
	// Definition is the supervisor's machine, ready to make instances from.
	Definition = fsm.Definition[State, Kind, Event, *Context, Effect]
	// Machine is one instance of the supervisor's machine.
	Machine = fsm.Machine[State, Kind, Event, *Context, Effect]

	spec       = fsm.Spec[State, Kind, Event, *Context, Effect]
	stateSpec  = fsm.StateSpec[State, Event, *Context, Effect]
	transition = fsm.TransitionSpec[State, Kind, Event, *Context, Effect]
	branchSpec = fsm.BranchSpec[State, Event, *Context]
	guardT     = fsm.Guard[State, Event, *Context]
	actionT    = fsm.Action[State, Event, *Context, Effect]
	out        = fsm.Out[State, Event, Effect]
)

var definition = sync.OnceValue(func() *Definition {
	def, err := fsm.Define(newSpec())
	if err != nil {
		// The spec is static, so this is a programming error, found by any test.
		panic("connsup: invalid definition: " + err.Error())
	}
	return def
})

// NewDefinition returns the supervisor's machine definition. It panics if the
// definition is invalid, which only a change to this package can cause.
func NewDefinition() *Definition { return definition() }

// phaseOf says what an observer sees in each leaf.
var phaseOf = map[State]Phase{
	Stopped: PhaseStopped, Connecting: PhaseConnecting, Waiting: PhaseWaiting,
	Connected: PhaseConnected, Healthy: PhaseConnected, Pinging: PhaseConnected, GaveUp: PhaseGaveUp,
}

// Actions have no error return, and that is deliberate (docs/design.md,
// "Actions don't return errors"). An action only changes a copy of the
// context and emits effects, and neither can fail. Dialling and pinging can,
// so they are effects: the runner does them, and their failure comes back as
// a DialFailed or PingFailed event, which this definition handles like any
// other. That keeps the saved state truthful, and puts failure handling here
// where it can be read and drawn.

func newSpec() *spec {
	return &spec{
		Root: Root,
		States: []stateSpec{
			{ID: Root, Type: fsm.Composite, Initial: Stopped},
			{ID: Stopped, Parent: Root, Entry: []actionT{notify(Stopped)}},
			// Stop leaves Running from any of its states, so the exits of the
			// states below it are what stop every timer and close the
			// connection. A Moore machine states what is true of each state,
			// and that is what keeps it true however the state is left.
			{ID: Running, Parent: Root, Type: fsm.Composite, Initial: Connecting},
			{
				ID: Connecting, Parent: Running,
				Entry: []actionT{notify(Connecting), dial, startTimer(TimerConnect, connectTimeout)},
				Exit:  []actionT{stopTimer(TimerConnect), cancelDial},
			},
			{ID: Retry, Parent: Running, Type: fsm.Choice, Branches: []branchSpec{
				// A choice is a junction: its guards see the context as it
				// was before the transition's actions, so before this
				// failure was counted. Failures is therefore one short, and
				// the guard adds the failure that is about to be recorded.
				{When: attemptsUsedUp, To: GaveUp},
				{To: Waiting},
			}},
			{
				ID: Waiting, Parent: Running,
				Entry: []actionT{notify(Waiting), startTimer(TimerBackoff, backoff)},
				Exit:  []actionT{stopTimer(TimerBackoff)},
			},
			{
				ID: Connected, Parent: Running, Type: fsm.Composite, Initial: Healthy,
				Entry: []actionT{notify(Connected)},
				Exit:  []actionT{closeConn},
			},
			{
				ID: Healthy, Parent: Connected,
				Entry: []actionT{startTimer(TimerHeartbeat, heartbeat)},
				Exit:  []actionT{stopTimer(TimerHeartbeat)},
			},
			{
				ID: Pinging, Parent: Connected,
				Entry: []actionT{ping, startTimer(TimerPingTimeout, pingTimeout)},
				Exit:  []actionT{stopTimer(TimerPingTimeout), cancelPing},
			},
			{ID: GaveUp, Parent: Running, Entry: []actionT{notify(GaveUp)}},
		},
		Transitions: transitions(),
	}
}

func transitions() []transition {
	return concat(
		lifecycle(),
		connecting(),
		waiting(),
		connected(),
		stale(),
	)
}

func concat(groups ...[]transition) []transition {
	var all []transition
	for _, g := range groups {
		all = append(all, g...)
	}
	return all
}

func lifecycle() []transition {
	return []transition{
		{From: Stopped, On: KindStart, To: Running, Do: []actionT{resetFailures}},
		{From: Stopped, On: KindStop, Type: fsm.Ignore},
		{From: GaveUp, On: KindStart, To: Connecting, Do: []actionT{resetFailures}},
		{From: Running, On: KindStart, Type: fsm.Ignore},
		{From: Running, On: KindStop, To: Stopped},
	}
}

func connecting() []transition {
	return []transition{
		{From: Connecting, On: KindDialled, When: dialIsCurrent, To: Connected, Do: []actionT{resetFailures}},
		// A late success for an attempt that has been given up on still
		// holds a connection, which only the machine knows to be unwanted.
		{From: Connecting, On: KindDialled, Else: true, Type: fsm.Internal, Do: []actionT{closeStale}},
		{From: Connecting, On: KindDialFailed, When: dialFailureIsCurrent, To: Retry, Do: []actionT{recordFailure}},
		{From: Connecting, On: KindDialFailed, Else: true, Type: fsm.Ignore},
		{From: Connecting, On: KindTimeout, When: timerIsCurrent(TimerConnect), To: Retry, Do: []actionT{recordFailure}},
		{From: Connecting, On: KindTimeout, Else: true, Type: fsm.Ignore},
	}
}

func waiting() []transition {
	return []transition{
		{From: Waiting, On: KindTimeout, When: timerIsCurrent(TimerBackoff), To: Connecting},
		{From: Waiting, On: KindTimeout, Else: true, Type: fsm.Ignore},
	}
}

func connected() []transition {
	return []transition{
		{From: Healthy, On: KindTimeout, When: timerIsCurrent(TimerHeartbeat), To: Pinging},
		{From: Healthy, On: KindTimeout, Else: true, Type: fsm.Ignore},
		{From: Pinging, On: KindPinged, When: pingIsCurrent, To: Healthy},
		{From: Pinging, On: KindPinged, Else: true, Type: fsm.Ignore},
		{From: Pinging, On: KindPingFailed, When: pingFailureIsCurrent, To: Retry, Do: []actionT{recordFailure}},
		{From: Pinging, On: KindPingFailed, Else: true, Type: fsm.Ignore},
		{From: Pinging, On: KindTimeout, When: timerIsCurrent(TimerPingTimeout), To: Retry, Do: []actionT{recordFailure}},
		{From: Pinging, On: KindTimeout, Else: true, Type: fsm.Ignore},
	}
}

// stale catches what the states above don't handle. An outcome that arrives
// where nothing waits for it is stale by definition, but a Dialled is still
// a connection to close.
func stale() []transition {
	return []transition{
		{From: Root, On: KindDialled, Type: fsm.Internal, Do: []actionT{closeStale}},
		{From: Root, On: KindDialFailed, Type: fsm.Ignore},
		{From: Root, On: KindPinged, Type: fsm.Ignore},
		{From: Root, On: KindPingFailed, Type: fsm.Ignore},
		{From: Root, On: KindTimeout, Type: fsm.Ignore},
	}
}

// guardOn narrows a guard to one event type. Any other event fails it.
func guardOn[E Event](name string, fn func(c *Context, ev E) bool) guardT {
	return guardT{Name: name, Fn: func(c *Context, ev Event, _ fsm.View[State]) bool {
		e, ok := ev.(E)
		return ok && fn(c, e)
	}}
}

var (
	// An outcome is current when it belongs to the latest attempt or ping.
	// Both counters only grow, so an old one can never match again.
	dialIsCurrent        = guardOn("attempt is current", func(c *Context, ev Dialled) bool { return ev.Attempt == c.Attempt })
	dialFailureIsCurrent = guardOn("attempt is current", func(c *Context, ev DialFailed) bool { return ev.Attempt == c.Attempt })
	pingIsCurrent        = guardOn("ping is current", func(c *Context, ev Pinged) bool { return ev.Seq == c.Seq })
	pingFailureIsCurrent = guardOn("ping is current", func(c *Context, ev PingFailed) bool { return ev.Seq == c.Seq })

	attemptsUsedUp = guardT{Name: "attempts used up", Fn: func(c *Context, _ Event, _ fsm.View[State]) bool {
		return c.Failures+1 >= c.Policy.MaxAttempts
	}}
)

func timerIsCurrent(name TimerName) guardT {
	return guardOn(string(name)+" timer is current", func(c *Context, ev Timeout) bool {
		return ev.Timer == name && c.Timers.Current(name, ev.Gen)
	})
}

func action(name string, fn func(c *Context, ev Event, o out)) actionT {
	return actionT{Name: name, Fn: func(_ context.Context, c *Context, ev Event, o out) { fn(c, ev, o) }}
}

func notify(s State) actionT {
	p := phaseOf[s]
	return action("notify "+p.String(), func(c *Context, _ Event, o out) {
		o.Emit(Notify{Status{Phase: p, Failures: c.Failures}})
	})
}

func connectTimeout(c *Context) time.Duration { return c.Policy.ConnectTimeout }
func pingTimeout(c *Context) time.Duration    { return c.Policy.PingTimeout }
func heartbeat(c *Context) time.Duration      { return c.Policy.Heartbeat }
func backoff(c *Context) time.Duration        { return c.backoff() }

func startTimer(name TimerName, after func(*Context) time.Duration) actionT {
	return action("start "+string(name)+" timer", func(c *Context, _ Event, o out) {
		o.Emit(StartTimer{Name: name, After: after(c), Gen: c.Timers.Arm(name)})
	})
}

func stopTimer(name TimerName) actionT {
	return action("stop "+string(name)+" timer", func(c *Context, _ Event, o out) {
		c.Timers.Disarm(name)
		o.Emit(StopTimer{Name: name})
	})
}

var (
	dial = action("dial", func(c *Context, _ Event, o out) {
		c.Attempt++
		o.Emit(Dial{Attempt: c.Attempt})
	})
	ping = action("ping", func(c *Context, _ Event, o out) {
		c.Seq++
		o.Emit(Ping{Seq: c.Seq, Attempt: c.Attempt})
	})
	// The attempt and ping counters only change on entry, so on exit they
	// still name the work this state asked for.
	cancelDial = action("cancel the dial", func(c *Context, _ Event, o out) {
		o.Emit(CancelDial{Attempt: c.Attempt})
	})
	cancelPing = action("cancel the ping", func(c *Context, _ Event, o out) {
		o.Emit(CancelPing{Seq: c.Seq})
	})
	closeConn = action("close connection", func(c *Context, _ Event, o out) {
		o.Emit(CloseConn{Attempt: c.Attempt, Reason: "leaving connected"})
	})
	closeStale = action("close stale connection", func(_ *Context, ev Event, o out) {
		if d, ok := ev.(Dialled); ok {
			o.Emit(CloseConn{Attempt: d.Attempt, Reason: "stale"})
		}
	})
	recordFailure = action("record failure", func(c *Context, _ Event, _ out) { c.Failures++ })
	resetFailures = action("reset failures", func(c *Context, _ Event, _ out) { c.Failures = 0 })
)
