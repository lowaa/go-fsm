// Package agent is a cut-down slop-bot agent, defined with the prototype API:
// its domain types, guards and actions here, and its definition in def.go.
package agent

import (
	"context"

	"github.com/lowaa/go-fsm/prototypes/fsm"
)

type State string

const (
	Agent State = "agent" // parallel: the three regions below

	Activity    State = "activity" // region
	Running     State = "running"  // everything Held interrupts; has deep history
	RunningH    State = "running.history"
	Starting    State = "starting"
	PickBusy    State = "pick_busy" // choice
	Busy        State = "busy"
	Refining    State = "refining"
	Working     State = "working"
	Settle      State = "settle" // choice, at a turn's end
	Between     State = "between"
	Idle        State = "idle"
	WaitingUser State = "waiting_user"
	Stalled     State = "stalled"
	Attached    State = "attached"
	AfterAttach State = "after_attach" // choice
	Dead        State = "dead"
	Exited      State = "exited"
	Crashed     State = "crashed"
	Paused      State = "paused" // not wired in yet
	Held        State = "held"   // at the plan's usage limit

	Lifecycle State = "lifecycle" // region
	LifeLive  State = "life_live"
	Draining  State = "draining"
	Ending    State = "ending"

	Turn     State = "turn" // region
	TurnNone State = "turn_none"
	Turning  State = "turning"
)

type Kind int

const (
	KindTurnStarted Kind = iota
	KindTurnEnded
	KindTell
	KindAttach
	KindHandBack
	KindExited
	KindResume
	KindLimitHit
	KindLimitReset
	KindDrain
	KindStopped
)

// Event is the sum type of everything the agent's actor feeds its machine.
type Event interface{ Kind() Kind }

type Outcome int

const (
	Completed Outcome = iota
	Interrupted
	Failed
)

type (
	TurnStarted struct{}
	TurnEnded   struct{ Outcome Outcome }
	Tell        struct{ From, Text string }
	Attach      struct{ Now bool }
	HandBack    struct{}
	ExitedEvent struct{ Code int }
	Resume      struct{}
	LimitHit    struct{}
	LimitReset  struct{}
	Drain       struct{}
	Stopped     struct{}
)

func (TurnStarted) Kind() Kind { return KindTurnStarted }
func (TurnEnded) Kind() Kind   { return KindTurnEnded }
func (Tell) Kind() Kind        { return KindTell }
func (Attach) Kind() Kind      { return KindAttach }
func (HandBack) Kind() Kind    { return KindHandBack }
func (ExitedEvent) Kind() Kind { return KindExited }
func (Resume) Kind() Kind      { return KindResume }
func (LimitHit) Kind() Kind    { return KindLimitHit }
func (LimitReset) Kind() Kind  { return KindLimitReset }
func (Drain) Kind() Kind       { return KindDrain }
func (Stopped) Kind() Kind     { return KindStopped }

// Effect is the sum type of the work the machine asks the actor to run.
type Effect interface{ effect() }

type (
	StopConversation struct{ Force bool }
	Deliver          struct{ Messages []string }
	Steer            struct{ Text string }
	NotifyUser       struct{ Text string }
)

func (StopConversation) effect() {}
func (Deliver) effect()          {}
func (Steer) effect()            {}
func (NotifyUser) effect()       {}

type TicketStatus int

const (
	TicketPreparing TicketStatus = iota
	TicketInProgress
)

// Ctx is the machine's context. The actor loads outside facts (the ticket,
// open asks) into it before each Fire, so guards stay pure.
type Ctx struct {
	Ticket   TicketStatus
	OpenAsks int
	Pending  []string
	Turns    int
}

type (
	guard  = fsm.Guard[State, Event, *Ctx]
	action = fsm.Action[State, Event, *Ctx, Effect]
	view   = fsm.View[State]
	out    = fsm.Out[State, Event, Effect]
)

// on narrows a guard to one event type, so it can read that event's fields
// without a type switch. An event of any other type fails the guard.
func on[T Event](g func(c *Ctx, ev T, in view) bool) guard {
	return func(c *Ctx, ev Event, in view) bool {
		t, ok := ev.(T)
		return ok && g(c, t, in)
	}
}

func preparing(c *Ctx, _ Event, _ view) bool  { return c.Ticket == TicketPreparing }
func hasOpenAsk(c *Ctx, _ Event, _ view) bool { return c.OpenAsks > 0 }

// lifeLive reads the lifecycle region from a transition in the activity region.
func lifeLive(_ *Ctx, _ Event, in view) bool { return in.Is(LifeLive) }

var (
	cleanExit  = on(func(_ *Ctx, ev ExitedEvent, _ view) bool { return ev.Code == 0 })
	turnFailed = on(func(_ *Ctx, ev TurnEnded, _ view) bool { return ev.Outcome == Failed })
)

func deliver(_ context.Context, c *Ctx, _ Event, o out) {
	if len(c.Pending) > 0 {
		o.Emit(Deliver{Messages: c.Pending})
		c.Pending = nil
	}
}

func queue(_ context.Context, c *Ctx, ev Event, _ out) {
	if t, ok := ev.(Tell); ok {
		c.Pending = append(c.Pending, t.Text)
	}
}

func steer(_ context.Context, _ *Ctx, ev Event, o out) {
	if t, ok := ev.(Tell); ok {
		o.Emit(Steer{Text: t.Text})
	}
}

func countTurn(_ context.Context, c *Ctx, _ Event, _ out) { c.Turns++ }

func notifyStalled(_ context.Context, _ *Ctx, _ Event, o out) {
	o.Emit(NotifyUser{Text: "agent stalled"})
}
