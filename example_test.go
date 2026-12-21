package statechart_test

import (
	"context"
	"fmt"

	"github.com/lowaa/go-statechart"
)

// A turnstile: a coin unlocks it, and a push lets one person through and
// locks it again. The machine never drives the hardware itself: it returns
// effects, and the owner runs them.

type state int

const (
	turnstile state = iota + 1
	locked
	unlocked
)

func (s state) String() string { return [...]string{"", "Turnstile", "Locked", "Unlocked"}[s] }

type kind int

const (
	coinKind kind = iota + 1
	pushKind
)

func (k kind) String() string { return [...]string{"", "coin", "push"}[k] }

type event interface{ Kind() kind }

type (
	coin struct{}
	push struct{}
)

func (coin) Kind() kind { return coinKind }
func (push) Kind() kind { return pushKind }

// counts is the machine's context: a pointer, with a deep Clone.
type counts struct{ Coins, People int }

func (c *counts) Clone() *counts { d := *c; return &d }

type effect string

type (
	stateSpec  = statechart.StateSpec[state, event, *counts, effect]
	transition = statechart.TransitionSpec[state, kind, event, *counts, effect]
	action     = statechart.Action[state, event, *counts, effect]
	out        = statechart.Out[state, event, effect]
)

var (
	takeCoin  = action{Name: "take the coin", Fn: func(_ context.Context, c *counts, _ event, _ out) { c.Coins++ }}
	letOneIn  = action{Name: "count them in", Fn: func(_ context.Context, c *counts, _ event, _ out) { c.People++ }}
	lockArm   = action{Name: "lock", Fn: func(_ context.Context, _ *counts, _ event, o out) { o.Emit("lock the arm") }}
	unlockArm = action{Name: "unlock", Fn: func(_ context.Context, _ *counts, _ event, o out) { o.Emit("unlock the arm") }}
)

func Example() {
	def, err := statechart.Define(&statechart.Spec[state, kind, event, *counts, effect]{
		Root: turnstile,
		States: []stateSpec{
			{ID: turnstile, Type: statechart.Composite, Initial: locked},
			{ID: locked, Parent: turnstile, Entry: []action{lockArm}},
			{ID: unlocked, Parent: turnstile, Entry: []action{unlockArm}},
		},
		Transitions: []transition{
			{From: locked, On: coinKind, To: unlocked, Do: []action{takeCoin}},
			{From: locked, On: pushKind, Type: statechart.Ignore},                             // it doesn't turn
			{From: unlocked, On: coinKind, Type: statechart.Internal, Do: []action{takeCoin}}, // a tip
			{From: unlocked, On: pushKind, To: locked, Do: []action{letOneIn}},
		},
	})
	if err != nil {
		panic(err)
	}

	ctx := context.Background()
	m := def.New(&counts{}, nil)
	m.OnCommit(func(_ context.Context, c *statechart.Commit[state, event, *counts]) error {
		// Save c.To and c.After here: the move takes effect only if this
		// returns nil.
		return nil
	})
	res, err := m.Start(ctx, coin{})
	if err != nil {
		panic(err)
	}
	fmt.Println(m.Configuration(), res.Effects)
	for _, ev := range []event{push{}, coin{}, coin{}, push{}} {
		res, err := m.Fire(ctx, ev)
		if err != nil {
			panic(err)
		}
		fmt.Println(ev.Kind(), "->", m.Configuration(), res.Effects)
	}
	fmt.Printf("%+v\n", *m.Context())
	// Output:
	// [Locked] [lock the arm]
	// push -> [Locked] []
	// coin -> [Unlocked] [unlock the arm]
	// coin -> [Unlocked] []
	// push -> [Locked] [lock the arm]
	// {Coins:2 People:1}
}
