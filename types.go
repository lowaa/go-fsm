// Package statechart is a typed, deterministic statechart library: hierarchical and
// parallel states, guards, entry, exit and transition actions, choices, deep
// and shallow history, and a commit hook that saves each move before anything
// outside the machine sees it. docs/design.md is the full specification.
package statechart

import (
	"context"
	"errors"
	"slices"
)

// HasKind is what an event must be: transitions match on its kind.
type HasKind[Kind comparable] interface{ Kind() Kind }

// Cloner is the context's deep copy. Actions change a clone, which becomes the
// current context only when the commit succeeds.
type Cloner[T any] interface{ Clone() T }

// View is a read-only look at a machine's configuration, for guards and
// actions that depend on another region.
type View[State comparable] interface {
	// Is reports whether s, or any state inside it, is active.
	Is(s State) bool
	// Configuration is the active leaves, in document order.
	Configuration() []State
}

// Out is an action's View, which can also raise events for its own machine,
// emit effects for the owner, and note details for the commit.
type Out[State comparable, Event, Effect any] interface {
	View[State]
	Raise(ev Event)
	Emit(f Effect)
	// Note adds a detail to the microstep's Commit.Notes, for what a
	// transition's static name can't say, such as an exit code.
	Note(s string)
	// Exited reports whether this microstep exits s itself: a composite
	// whose children change isn't exited. It answers the same in every
	// action, so an entry action can tell a move from a sibling from a
	// re-entry.
	Exited(s State) bool
}

// Guard is a named, pure predicate. Go has no usable name for a closure, so
// the name is what the diagram, the listing and the observer show. A zero
// Guard means no guard.
type Guard[State comparable, Event, Ctx any] struct {
	Name string
	Fn   func(c Ctx, ev Event, in View[State]) bool
}

func (g Guard[S, E, C]) set() bool { return g.Fn != nil || g.Name != "" }

// Action is a named callback that changes the context and may raise events
// and emit effects. It never does I/O: that's what effects are for.
type Action[State comparable, Event, Ctx, Effect any] struct {
	Name string
	Fn   func(ctx context.Context, c Ctx, ev Event, out Out[State, Event, Effect])
}

// StateType says what a state is.
type StateType int

const (
	Leaf StateType = iota
	Composite
	Parallel
	Choice
	DeepHistory
	ShallowHistory
)

func (t StateType) String() string {
	switch t {
	case Leaf:
		return "leaf"
	case Composite:
		return "composite"
	case Parallel:
		return "parallel"
	case Choice:
		return "choice"
	case DeepHistory:
		return "deep history"
	case ShallowHistory:
		return "shallow history"
	}
	return "unknown"
}

func (t StateType) pseudo() bool  { return t == Choice || t == DeepHistory || t == ShallowHistory }
func (t StateType) history() bool { return t == DeepHistory || t == ShallowHistory }

// TransitionType says how a transition behaves. Normal is SCXML's
// type="internal": local when its target is inside a composite source.
type TransitionType int

const (
	Normal TransitionType = iota
	// Internal has no target and exits nothing: only its actions run.
	Internal
	// Reenter exits and re-enters its source, landing on To if set.
	Reenter
	// Ignore handles the event by doing nothing, which stops the search.
	Ignore
)

func (t TransitionType) String() string {
	switch t {
	case Normal:
		return "normal"
	case Internal:
		return "internal"
	case Reenter:
		return "reenter"
	case Ignore:
		return "ignore"
	}
	return "unknown"
}

// Spec is a definition as data, which Define validates and compiles.
type Spec[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any] struct {
	Root        State
	States      []StateSpec[State, Event, Ctx, Effect]
	Transitions []TransitionSpec[State, Kind, Event, Ctx, Effect]
}

// StateSpec has the fields of every state type; Define reports any that don't
// apply to the row's Type. A zero Parent means none, which only the Root may
// have, so the state type's zero value can't name a state.
type StateSpec[State comparable, Event, Ctx, Effect any] struct {
	ID       State
	Parent   State
	Type     StateType
	Initial  State                                   // Composite
	Default  State                                   // DeepHistory, ShallowHistory
	Branches []BranchSpec[State, Event, Ctx, Effect] // Choice
	Entry    []Action[State, Event, Ctx, Effect]
	Exit     []Action[State, Event, Ctx, Effect]
	Unused   bool
}

// BranchSpec is one branch of a choice. A choice's branches are tried in
// order; the first whose guard passes wins, and the last has no guard. A
// branch's Do and Emit run after those of the transition that reached the
// choice.
type BranchSpec[State comparable, Event, Ctx, Effect any] struct {
	// Name is optional: it labels the branch in the diagram, the listing and
	// Commit.Taken, which otherwise call it "Choice --N--> To", N its number
	// from 1, so two branches to one target differ. It can't contain
	// a line break.
	Name string
	When Guard[State, Event, Ctx]
	To   State
	Do   []Action[State, Event, Ctx, Effect]
	Emit []Effect
}

// TransitionSpec is one transition, declared on its source state.
type TransitionSpec[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any] struct {
	// Name is optional. When set, it names the transition in errors, the
	// observer, Mermaid, Describe, Taken and Note.Transition; otherwise the name
	// is "From --On--> To", or "From --On--> internal", "ignore" or "reenter"
	// for a transition with no To. Names needn't be unique: a reason shared
	// by many states' transitions, such as "crashed", is one name. They can't
	// contain a line break, which would split the diagram and the listing.
	Name string
	From State
	On   Kind
	When Guard[State, Event, Ctx]
	Else bool
	Type TransitionType
	To   State
	Do   []Action[State, Event, Ctx, Effect]
	Emit []Effect
}

// Snapshot is everything Restore needs: the active leaves and the history
// records, keyed by the composite they belong to.
type Snapshot[State comparable] struct {
	Leaves  []State
	History map[State][]State
}

// Result is what a Start or Fire produced. It is never nil. Unprocessed holds,
// in order, the events taken but not finished when an error stopped the run.
type Result[Event, Effect any] struct {
	Effects     []Effect
	Unprocessed []Event
}

// Commit is what the commit hook saves: the move, and the context before and
// after the microstep's actions. The hook must not keep or change the
// contexts: After becomes the live one. The move is the hook's own copy.
type Commit[State comparable, Event, Ctx any] struct {
	Microstep[State, Event]
	Before, After Ctx
}

// Microstep is one microstep's move: what the commit hook saves, and what
// the Observer is told once it has committed. Each gets a copy of its own,
// which it may keep or change.
type Microstep[State comparable, Event any] struct {
	Event Event
	// Start is set for Start's initial microstep, whose From is empty and
	// which takes no transition.
	Start    bool
	From, To *Snapshot[State]
	// Taken is the microstep's transitions, in the order they ran, with
	// where each came from and went.
	Taken []Taken[State]
	// Notes are the details the actions added with Out.Note, in the order
	// they ran.
	Notes []Note[State]
}

// Drop is an event that no transition took, for Observer.Dropped.
type Drop[State comparable, Event any] struct {
	Event Event
	// Unhandled is set when nothing handled the event; when false, a
	// transition ignored it on purpose.
	Unhandled bool
	// In is the snapshot it was dropped in.
	In *Snapshot[State]
}

// Note is a detail an action added with Out.Note, with where it came from,
// so a hook can pick out one region's notes.
type Note[State comparable] struct {
	Text string
	// Region is the innermost region, a child of a parallel state, holding
	// the entry or exit action's state, or the transition's source, as in
	// Taken.Region. It is the zero value outside any parallel state.
	Region State
	// Transition names the transition whose action, or whose branch's
	// action, added the note, and Taken is its index in the microstep's
	// Taken, as names needn't be unique. For an entry or exit action,
	// Transition is empty and Taken is -1.
	Transition string
	Taken      int
}

// Taken is one transition of a microstep.
type Taken[State comparable] struct {
	Name string
	// Region is the innermost region, a child of a parallel state, that holds
	// From, or From itself if it is one. It is the zero value when From isn't
	// inside a parallel state.
	Region State
	From   State
	// To is where the transition landed after its choices: a history state
	// stays as it is, and the states it led to are in Microstep.To and
	// Commit.After. It is the zero value for an internal transition.
	To State
	// Branches names the choice branches it took, in order.
	Branches []string
}

// CommitFunc saves a move. Returning an error aborts the microstep.
type CommitFunc[State comparable, Event, Ctx any] func(ctx context.Context, c *Commit[State, Event, Ctx]) error

// Observer is told of each microstep that committed, and of each event that
// was ignored or unhandled. It's told in structs, so what it's told can grow
// without breaking it. Observers tells several.
type Observer[State comparable, Event any] interface {
	Microstep(m *Microstep[State, Event])
	Dropped(d *Drop[State, Event])
}

// Observers is an Observer that tells each of obs in turn, each with a copy
// of its own. Nil ones are left out; with none left it is nil, so the
// machine has no observer to tell.
func Observers[State comparable, Event any](obs ...Observer[State, Event]) Observer[State, Event] {
	os := slices.DeleteFunc(slices.Clone(obs), func(o Observer[State, Event]) bool { return o == nil })
	switch len(os) {
	case 0:
		return nil
	case 1:
		return os[0]
	}
	return observers[State, Event](os)
}

type observers[S comparable, E any] []Observer[S, E]

func (os observers[S, E]) Microstep(m *Microstep[S, E]) {
	for i, o := range os {
		if i < len(os)-1 {
			o.Microstep(m.clone())
		} else {
			o.Microstep(m)
		}
	}
}

func (os observers[S, E]) Dropped(d *Drop[S, E]) {
	for i, o := range os {
		if i < len(os)-1 {
			c := *d
			c.In = d.In.clone()
			o.Dropped(&c)
		} else {
			o.Dropped(d)
		}
	}
}

// Options tunes a machine; nil means the defaults.
type Options[State comparable, Event any] struct {
	// MaxChain bounds the raised events one Fire handles; default 64.
	MaxChain int
	Observer Observer[State, Event]
}

const defaultMaxChain = 64

var (
	ErrUnhandled       = errors.New("statechart: unhandled event")
	ErrAmbiguous       = errors.New("statechart: more than one guard passed")
	ErrConflict        = errors.New("statechart: conflicting transitions")
	ErrCommit          = errors.New("statechart: commit failed")
	ErrLivelock        = errors.New("statechart: raised-event chain too long")
	ErrReentrant       = errors.New("statechart: Fire or Start called from inside the machine")
	ErrInvalidSnapshot = errors.New("statechart: invalid snapshot")
	ErrNotStarted      = errors.New("statechart: Fire before Start")
	ErrStarted         = errors.New("statechart: already started")
	ErrInvalidSpec     = errors.New("statechart: invalid spec")
)

func (s *Snapshot[S]) clone() *Snapshot[S] {
	if s == nil {
		return nil
	}
	c := &Snapshot[S]{Leaves: slices.Clone(s.Leaves)}
	if s.History != nil {
		c.History = make(map[S][]S, len(s.History))
		for p, rec := range s.History {
			c.History[p] = slices.Clone(rec)
		}
	}
	return c
}

func (m *Microstep[S, E]) clone() *Microstep[S, E] {
	c := *m
	c.From, c.To = m.From.clone(), m.To.clone()
	c.Taken = slices.Clone(m.Taken)
	for i := range c.Taken {
		c.Taken[i].Branches = slices.Clone(c.Taken[i].Branches)
	}
	c.Notes = slices.Clone(m.Notes)
	return &c
}
