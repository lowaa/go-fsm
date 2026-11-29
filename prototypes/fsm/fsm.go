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

// Action is named, like Guard, so the diagram, the listing and the observer
// can show it: Go has no usable name for a closure.
type Action[State comparable, Event, Ctx, Effect any] struct {
	Name string
	Fn   func(ctx context.Context, c Ctx, ev Event, out Out[State, Event, Effect])
}

// Guard is named for the same reason. A zero Guard means none.
type Guard[State comparable, Event, Ctx any] struct {
	Name string
	Fn   func(c Ctx, ev Event, in View[State]) bool
}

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
	// Normal is the default: local when its target is inside a composite
	// source, as SCXML's type="internal" (docs/design.md, Transition domains).
	Normal TransitionType = iota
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

func Define[State, Kind comparable, Event HasKind[Kind], Ctx Cloner[Ctx], Effect any](spec *Spec[State, Kind, Event, Ctx, Effect]) (*Definition[State, Kind, Event, Ctx, Effect], error) {
	return &Definition[State, Kind, Event, Ctx, Effect]{}, nil
}

type Snapshot[State comparable] struct {
	Leaves  []State
	History map[State][]State
}

// Result is what a Start or Fire produced. Unprocessed holds, in order, the
// events not handled when an error stopped the run.
type Result[Event, Effect any] struct {
	Effects     []Effect
	Unprocessed []Event
}

// Options tunes a machine; nil means the defaults.
type Options[State comparable, Event any] struct {
	MaxChain int // raised events per Fire; default 64
	Observer Observer[State, Event]
}

// Observer is a sketch: it is told of each microstep, and of events that were
// ignored or unhandled.
type Observer[State comparable, Event any] interface {
	Microstep(ev Event, transitions []string, from, to *Snapshot[State])
	Dropped(ev Event, unhandled bool)
}

// Cloner is the context's deep copy: actions change a clone, which becomes the
// current context only when the commit succeeds.
type Cloner[T any] interface{ Clone() T }

// Commit is what the hook saves: the move, and the context before and after
// the microstep's actions. The hook must not keep or change the contexts:
// After becomes the live one.
type Commit[State comparable, Event, Ctx any] struct {
	Event         Event
	From, To      *Snapshot[State]
	Before, After Ctx
}

type CommitFunc[State comparable, Event, Ctx any] func(ctx context.Context, c *Commit[State, Event, Ctx]) error

type Definition[State, Kind comparable, Event HasKind[Kind], Ctx Cloner[Ctx], Effect any] struct{}

// Receivers use short type parameter names; godoc shows the declarations'.

func (d *Definition[S, K, E, C, F]) New(c C, opts *Options[S, E]) *Machine[S, K, E, C, F] {
	return &Machine[S, K, E, C, F]{}
}

func (d *Definition[S, K, E, C, F]) Restore(c C, snap *Snapshot[S], opts *Options[S, E]) (*Machine[S, K, E, C, F], error) {
	return &Machine[S, K, E, C, F]{}, nil
}

func (d *Definition[S, K, E, C, F]) Mermaid() string  { return "" }
func (d *Definition[S, K, E, C, F]) Describe() string { return "" }

type Machine[State, Kind comparable, Event HasKind[Kind], Ctx Cloner[Ctx], Effect any] struct{}

func (m *Machine[S, K, E, C, F]) OnCommit(f CommitFunc[S, E, C]) {}

// Start enters the initial configuration as a microstep of its own, with ev
// as the event its entry actions see.
func (m *Machine[S, K, E, C, F]) Start(ctx context.Context, ev E) (*Result[E, F], error) {
	return &Result[E, F]{}, nil
}

// Fire runs ev, and the events it raises, to completion. The result is never
// nil: it holds the effects of the microsteps that completed, even on error.
func (m *Machine[S, K, E, C, F]) Fire(ctx context.Context, ev E) (*Result[E, F], error) {
	return &Result[E, F]{}, nil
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
	ErrReentrant       = errors.New("fsm: Fire or Start called from inside the machine")
	ErrInvalidSnapshot = errors.New("fsm: invalid snapshot")
	ErrNotStarted      = errors.New("fsm: Fire before Start")
	ErrStarted         = errors.New("fsm: already started")
)
