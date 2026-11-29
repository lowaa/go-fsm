package agent

import "github.com/lowaa/go-fsm/prototypes/fsm"

type (
	definition = fsm.Definition[State, Kind, Event, *Ctx, Effect]
	state      = fsm.StateSpec[State, Event, *Ctx, Effect]
	transition = fsm.TransitionSpec[State, Kind, Event, *Ctx, Effect]
	branch     = fsm.BranchSpec[State, Event, *Ctx]
)

func Define() (*definition, error) {
	return fsm.Define(&fsm.Spec[State, Kind, Event, *Ctx, Effect]{
		Root: Agent,
		States: []state{
			{ID: Agent, Type: fsm.Parallel},

			{ID: Activity, Parent: Agent, Type: fsm.Composite, Initial: Running},
			{ID: Running, Parent: Activity, Type: fsm.Composite, Initial: Starting},
			{ID: RunningH, Parent: Running, Type: fsm.DeepHistory, Default: Idle},
			{ID: Starting, Parent: Running},
			{ID: PickBusy, Parent: Running, Type: fsm.Choice, Branches: []branch{
				{When: preparing, To: Refining},
				{To: Working},
			}},
			{ID: Busy, Parent: Running, Type: fsm.Composite, Initial: Refining},
			{ID: Refining, Parent: Busy},
			{ID: Working, Parent: Busy},
			{ID: Settle, Parent: Running, Type: fsm.Choice, Branches: []branch{
				{When: hasOpenAsk, To: WaitingUser}, // tried in order: the first that passes wins
				{When: turnFailed, To: Stalled},
				{To: Idle},
			}},
			{ID: Between, Parent: Running, Type: fsm.Composite, Initial: Idle},
			{ID: Idle, Parent: Between},
			{ID: WaitingUser, Parent: Between},
			{ID: Stalled, Parent: Between, Entry: []action{notifyStalled}},
			{ID: Attached, Parent: Running},
			{ID: AfterAttach, Parent: Running, Type: fsm.Choice, Branches: []branch{
				{When: hasOpenAsk, To: WaitingUser},
				{To: Idle},
			}},
			{ID: Dead, Parent: Running, Type: fsm.Composite, Initial: Exited},
			{ID: Exited, Parent: Dead},
			{ID: Crashed, Parent: Dead},
			{ID: Paused, Parent: Running, Unused: true},
			{ID: Held, Parent: Activity},

			{ID: Lifecycle, Parent: Agent, Type: fsm.Composite, Initial: LifeLive},
			{ID: LifeLive, Parent: Lifecycle},
			{ID: Draining, Parent: Lifecycle},
			{ID: Ending, Parent: Lifecycle},

			{ID: Turn, Parent: Agent, Type: fsm.Composite, Initial: TurnNone},
			{ID: TurnNone, Parent: Turn},
			{ID: Turning, Parent: Turn},
		},
		Transitions: []transition{
			{From: Starting, On: KindTurnStarted, To: PickBusy},
			{From: Between, On: KindTurnStarted, To: PickBusy},
			{From: Running, On: KindTell, Type: fsm.Internal, Do: []action{queue}}, // before a turn: queued, not unhandled
			{From: Between, On: KindTell, Type: fsm.Internal, Do: []action{queue, deliver}},
			{From: Busy, On: KindTell, Type: fsm.Internal, Do: []action{steer}},
			{From: Busy, On: KindTurnEnded, To: Settle, Do: []action{countTurn}},
			{From: Busy, On: KindAttach, When: lifeLive, To: Attached, Emit: []Effect{StopConversation{}}},
			{From: Between, On: KindAttach, When: lifeLive, To: Attached, Emit: []Effect{StopConversation{}}},
			{From: Attached, On: KindHandBack, To: AfterAttach},
			{From: Attached, On: KindExited, Type: fsm.Ignore},
			{From: Running, On: KindExited, When: cleanExit, To: Exited},
			{From: Running, On: KindExited, Else: true, To: Crashed},
			{From: Dead, On: KindResume, To: Idle},
			{From: Running, On: KindLimitHit, To: Held},
			{From: Held, On: KindLimitReset, To: RunningH},

			{From: LifeLive, On: KindDrain, To: Draining, Emit: []Effect{StopConversation{Force: false}}},
			{From: Draining, On: KindStopped, To: Ending},

			{From: TurnNone, On: KindTurnStarted, To: Turning},
			{From: Turning, On: KindTurnEnded, To: TurnNone},
		},
	})
}
