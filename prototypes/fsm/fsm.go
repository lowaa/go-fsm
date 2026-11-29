// Package fsm prototypes the API in docs/design.md. Every body is a stub: the
// prototypes compile, so their shape can be judged, but nothing runs.
package fsm

import (
	"context"
	"errors"
)

// HasKind is what an event must be: transitions match on its kind.
type HasKind[Kind comparable] interface{ Kind() Kind }

// View is a read-only look at a machine's configuration, for guards and
// actions that depend on another region. It can't fire the machine.
type View[State comparable] interface {
	Is(s State) bool
	Configuration() []State
}

// Out is an action's View, plus raising events for its own machine and
// emitting effects for the owner.
type Out[State comparable, Event, Effect any] interface {
	View[State]
	Raise(ev Event)
	Emit(f Effect)
}

type Action[State comparable, Event, Ctx, Effect any] func(ctx context.Context, c Ctx, ev Event, out Out[State, Event, Effect])
type Guard[State comparable, Event, Ctx any] func(c Ctx, ev Event, in View[State]) bool

type StateType int

const (
	Leaf StateType = iota
	Composite
	Parallel
	Choice
	DeepHistory
	ShallowHistory
)

type TransitionType int

const (
	External TransitionType = iota
	Internal
	Reenter
	Ignore
)

type Spec[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any] struct {
	Root        State
	States      []StateSpec[State, Event, Ctx, Effect]
	Transitions []TransitionSpec[State, Kind, Event, Ctx, Effect]
}

// StateSpec has the fields of every state type; Define reports any that
// don't apply to the row's Type. A zero Parent means none, which only the
// Root may have, so the state type's zero value can't name a state.
type StateSpec[State comparable, Event, Ctx, Effect any] struct {
	ID       State
	Parent   State
	Type     StateType
	Initial  State                           // Composite
	Default  State                           // DeepHistory, ShallowHistory
	Branches []BranchSpec[State, Event, Ctx] // Choice
	Entry    []Action[State, Event, Ctx, Effect]
	Exit     []Action[State, Event, Ctx, Effect]
	Unused   bool
}

// BranchSpec is one branch of a choice. A choice's branches are tried in
// order; the first whose guard passes wins.
// The last has no guard, so a choice is total.
type BranchSpec[State comparable, Event, Ctx any] struct {
	When Guard[State, Event, Ctx]
	To   State
}

type TransitionSpec[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any] struct {
	From State
	On   Kind
	When Guard[State, Event, Ctx]
	Else bool
	Type TransitionType
	To   State
	Do   []Action[State, Event, Ctx, Effect]
	Emit []Effect
}

func Define[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any](spec *Spec[State, Kind, Event, Ctx, Effect]) (*Definition[State, Kind, Event, Ctx, Effect], error) {
	return &Definition[State, Kind, Event, Ctx, Effect]{}, nil
}

type Snapshot[State comparable] struct {
	Leaves  []State
	History map[State][]State
}

type Result[Effect any] struct {
	Effects []Effect
}

type CommitFunc[State comparable, Event any] func(ctx context.Context, from, to *Snapshot[State], ev Event) error

type Definition[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any] struct{}

// Receivers use short type parameter names; godoc shows the declarations'.

func (d *Definition[S, K, E, C, F]) New(c C) *Machine[S, K, E, C, F] {
	return &Machine[S, K, E, C, F]{}
}

func (d *Definition[S, K, E, C, F]) Restore(c C, snap *Snapshot[S]) (*Machine[S, K, E, C, F], error) {
	return &Machine[S, K, E, C, F]{}, nil
}

func (d *Definition[S, K, E, C, F]) Mermaid() string  { return "" }
func (d *Definition[S, K, E, C, F]) Describe() string { return "" }

type Machine[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any] struct{}

func (m *Machine[S, K, E, C, F]) OnCommit(f CommitFunc[S, E]) {}

func (m *Machine[S, K, E, C, F]) Fire(ctx context.Context, ev E) (*Result[F], error) {
	return &Result[F]{}, nil
}

func (m *Machine[S, K, E, C, F]) Is(s S) bool            { return false }
func (m *Machine[S, K, E, C, F]) Configuration() []S     { return nil }
func (m *Machine[S, K, E, C, F]) Snapshot() *Snapshot[S] { return &Snapshot[S]{} }
func (m *Machine[S, K, E, C, F]) Can(ev E) bool          { return false }
func (m *Machine[S, K, E, C, F]) Context() (c C)         { return c }

var (
	ErrUnhandled       = errors.New("fsm: unhandled event")
	ErrAmbiguous       = errors.New("fsm: more than one guard passed")
	ErrConflict        = errors.New("fsm: conflicting transitions")
	ErrCommit          = errors.New("fsm: commit failed")
	ErrLivelock        = errors.New("fsm: raised-event chain too long")
	ErrReentrant       = errors.New("fsm: Fire called from an action")
	ErrInvalidSnapshot = errors.New("fsm: invalid snapshot")
)
