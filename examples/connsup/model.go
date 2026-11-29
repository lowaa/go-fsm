package connsup

import (
	"fmt"
	"maps"
	"time"
)

// State identifies a state of the machine. The zero value is unused:
// go-fsm reads a zero ID as "none".
type State int

// The states. Running holds the work, and Connected the live connection.
const (
	Root State = iota + 1
	Stopped
	Running
	Connecting
	Retry // a choice: Waiting, or GaveUp when the attempts are used up
	Waiting
	Connected
	Healthy
	Pinging
	GaveUp
)

var stateNames = [...]string{
	Root: "Root", Stopped: "Stopped", Running: "Running", Connecting: "Connecting",
	Retry: "Retry", Waiting: "Waiting", Connected: "Connected", Healthy: "Healthy",
	Pinging: "Pinging", GaveUp: "GaveUp",
}

func (s State) String() string { return stateNames[s] }

// Kind is an event's kind, which transitions match on.
type Kind int

// The event kinds.
const (
	KindStart Kind = iota + 1
	KindStop
	KindDialled
	KindDialFailed
	KindPinged
	KindPingFailed
	KindTimeout
)

var kindNames = [...]string{
	KindStart: "Start", KindStop: "Stop", KindDialled: "Dialled", KindDialFailed: "DialFailed",
	KindPinged: "Pinged", KindPingFailed: "PingFailed", KindTimeout: "Timeout",
}

func (k Kind) String() string { return kindNames[k] }

// TimerName names one of the machine's timers. At most one of each is armed.
type TimerName string

// The timers.
const (
	TimerConnect     TimerName = "connect"
	TimerBackoff     TimerName = "backoff"
	TimerHeartbeat   TimerName = "heartbeat"
	TimerPingTimeout TimerName = "ping-timeout"
)

// Event is anything the machine reacts to.
type Event interface{ Kind() Kind }

// Start asks the supervisor to connect.
type Start struct{}

// Stop asks the supervisor to disconnect and stand down.
type Stop struct{}

// Dialled reports that dial Attempt succeeded.
type Dialled struct{ Attempt int }

// DialFailed reports that dial Attempt failed.
type DialFailed struct {
	Attempt int
	Err     error
}

// Pinged reports that ping Seq succeeded.
type Pinged struct{ Seq int }

// PingFailed reports that ping Seq failed.
type PingFailed struct {
	Seq int
	Err error
}

// Timeout reports that a timer went off. Gen says which arming of it: a timer
// that was stopped can still deliver, and its Gen is then out of date.
type Timeout struct {
	Timer TimerName
	Gen   int
}

// Kind implements Event.
func (Start) Kind() Kind { return KindStart }

// Kind implements Event.
func (Stop) Kind() Kind { return KindStop }

// Kind implements Event.
func (Dialled) Kind() Kind { return KindDialled }

// Kind implements Event.
func (DialFailed) Kind() Kind { return KindDialFailed }

// Kind implements Event.
func (Pinged) Kind() Kind { return KindPinged }

// Kind implements Event.
func (PingFailed) Kind() Kind { return KindPingFailed }

// Kind implements Event.
func (Timeout) Kind() Kind { return KindTimeout }

// Effect is work the machine asks its owner to do.
type Effect interface{ effect() }

// Dial asks for a connection. Its outcome is a Dialled or DialFailed.
type Dial struct{ Attempt int }

// Ping asks for a ping over the connection that dial Attempt made. Its
// outcome is a Pinged or PingFailed.
type Ping struct{ Seq, Attempt int }

// CloseConn asks for the connection that dial Attempt made to be closed,
// and says why, for the runner's log.
type CloseConn struct {
	Attempt int
	Reason  string
}

// CancelDial asks for the context of dial Attempt to be cancelled. The machine
// asks when it leaves Connecting, so a dial that outlives its attempt (a
// timeout, a Stop) doesn't run on until the owner shuts down. A dial that
// already succeeded keeps its connection: cancelling only ends work in flight.
type CancelDial struct{ Attempt int }

// CancelPing asks for the context of ping Seq to be cancelled, as CancelDial
// does for a dial, when the machine leaves Pinging.
type CancelPing struct{ Seq int }

// StartTimer asks for a Timeout{Name, Gen} after After.
type StartTimer struct {
	Name  TimerName
	After time.Duration
	Gen   int
}

// StopTimer asks for the named timer to be stopped.
type StopTimer struct{ Name TimerName }

// Notify tells observers the new status.
type Notify struct{ Status Status }

func (Dial) effect()       {}
func (Ping) effect()       {}
func (CancelDial) effect() {}
func (CancelPing) effect() {}
func (CloseConn) effect()  {}
func (StartTimer) effect() {}
func (StopTimer) effect()  {}
func (Notify) effect()     {}

// Phase is what an observer needs to know of the machine's state.
type Phase int

// The phases.
const (
	PhaseStopped Phase = iota + 1
	PhaseConnecting
	PhaseWaiting
	PhaseConnected
	PhaseGaveUp
)

var phaseNames = [...]string{
	PhaseStopped: "stopped", PhaseConnecting: "connecting", PhaseWaiting: "waiting",
	PhaseConnected: "connected", PhaseGaveUp: "gave up",
}

func (p Phase) String() string { return phaseNames[p] }

// Status is the supervisor's observable state, and what the Store saves. It
// is comparable, so "has it changed" is ==.
type Status struct {
	Phase    Phase
	Failures int // consecutive, since the last connection or Start
}

// Policy is the supervisor's timing and limits. It lives in the machine's
// context because guards and actions can only see the context.
type Policy struct {
	ConnectTimeout time.Duration
	PingTimeout    time.Duration
	Heartbeat      time.Duration
	BackoffBase    time.Duration
	BackoffCap     time.Duration
	MaxAttempts    int
}

// DefaultPolicy is what a zero field of a Config's Policy becomes.
var DefaultPolicy = Policy{
	ConnectTimeout: 10 * time.Second,
	PingTimeout:    5 * time.Second,
	Heartbeat:      30 * time.Second,
	BackoffBase:    time.Second,
	BackoffCap:     time.Minute,
	MaxAttempts:    5,
}

// Context is the machine's data. It is plain values and maps, so Clone is
// deep, and anything with a lifetime (connections, timers) stays out in the
// runner.
type Context struct {
	Policy   Policy
	Attempt  int // the latest dial, never reset: an outcome is stale if it differs
	Seq      int // the latest ping, likewise
	Failures int
	NextGen  int
	// Gens is the generation of each armed timer. A timer that isn't armed
	// has no entry, so a Timeout for it is stale whatever its Gen.
	Gens map[TimerName]int
}

// NewContext is the context of a machine that hasn't started.
func NewContext(p Policy) *Context {
	return &Context{Policy: p, Gens: map[TimerName]int{}}
}

// Clone returns a deep copy.
func (c *Context) Clone() *Context {
	d := *c
	d.Gens = maps.Clone(c.Gens)
	return &d
}

// arm records a new generation for the timer and returns it.
func (c *Context) arm(name TimerName) int {
	if c.Gens == nil {
		c.Gens = map[TimerName]int{}
	}
	c.NextGen++
	c.Gens[name] = c.NextGen
	return c.NextGen
}

func (c *Context) disarm(name TimerName) { delete(c.Gens, name) }

// current reports whether gen is the armed generation of the timer.
func (c *Context) current(name TimerName, gen int) bool {
	g, ok := c.Gens[name]
	return ok && g == gen
}

// backoff is the wait after the Failures-th failure: the base, doubled for
// each earlier failure, up to the cap.
func (c *Context) backoff() time.Duration {
	d := c.Policy.BackoffBase
	for i := 1; i < c.Failures && d < c.Policy.BackoffCap; i++ {
		d *= 2
	}
	return min(d, c.Policy.BackoffCap)
}

func (s Status) String() string { return fmt.Sprintf("%v (%d failures)", s.Phase, s.Failures) }
