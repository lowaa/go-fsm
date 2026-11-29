package fsmtest

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sort"
	"testing"

	"github.com/lowaa/go-fsm"
)

// Problem is one event that an explored configuration did not handle cleanly:
// the configuration it was fired in, the event, and the error it gave.
// Snapshot is nil when Start itself failed.
//
// A Seed that failed to restore is a Problem with the seed's Snapshot, a zero
// Event and the Restore error. A failed Exploration.Invariant is a Problem
// whose Err wraps ErrInvariant, whose Event is the first event found to reach
// the configuration that breaks it, and whose Snapshot is the configuration
// that event was fired in; for the machine Start reaches the Event is Start's,
// and for a seed it is a zero Event, and the Snapshot is the configuration
// reached. Each configuration that breaks it is reported once, by the first
// event that reaches it, not again by every event that leaves it as it is.
type Problem[State comparable, Event any] struct {
	Snapshot *fsm.Snapshot[State]
	Event    Event
	Err      error
	// Reached is the configuration that broke the invariant, for a failed
	// Exploration.Invariant; nil otherwise.
	Reached *fsm.Snapshot[State]
}

// Report is what Exhaust found.
type Report[State comparable, Event any] struct {
	// Problems are the events that failed, in exploration order.
	Problems []Problem[State, Event]
	// Visited are the states active in the configurations explored, in
	// first-seen order: every leaf, and any Exploration.Reach state that was
	// active as a leaf or as an ancestor of one. Other ancestors are implied
	// by the leaves.
	Visited []State
}

// ErrInvariant is wrapped by the Err of a Problem for an Exploration.Invariant
// that failed. IsUnhandled does not accept it.
var ErrInvariant = errors.New("fsmtest: invariant failed")

// Seed is a configuration to explore from, with the context it has.
type Seed[State comparable, Ctx any] struct {
	Snapshot *fsm.Snapshot[State]
	Ctx      Ctx
}

// Exploration is what Exhaust explores from, and what AssertExhaustive
// accepts.
type Exploration[State comparable, Event, Ctx any] struct {
	// NewCtx makes the context the first machine starts with. When nil and
	// From is set, Start is skipped and only the seeds are explored; one of
	// the two must be set. Each
	// configuration reached carries the context the event that reached it
	// produced, so states reached only after the context changes are
	// explored.
	NewCtx func() Ctx
	// Key, when set, makes the context part of what tells two configurations
	// apart: an item's key is its active states, its history and Key(ctx). A
	// key over unbounded context data, such as a counter, explores forever,
	// so set Limit or key over a bounded summary of the context. When nil, a
	// configuration is explored once, with the first context that reached it.
	Key func(c Ctx) string
	// Start is the event the first machine starts with.
	Start Event
	// Events are fired in every configuration reached.
	Events []Event
	// EventsFor, when set, adds events derived from each configuration's
	// context, fired after Events: for events whose fields must match the
	// context to be current, such as an attempt number or a timer's
	// generation, so both their current and their stale forms are explored.
	EventsFor func(c Ctx) []Event
	// Limit stops the exploration after that many configurations, when > 0.
	Limit int
	// Reach lists states that AssertExhaustive requires the exploration to
	// have visited, active as a leaf or as an ancestor of one.
	Reach []State
	// Allow lists the problems AssertExhaustive accepts, for example
	// IsUnhandled for events some states deliberately don't handle.
	Allow []func(Problem[State, Event]) bool
	// From lists configurations to explore as well as, and after, the one
	// Start reaches, for states that are costly to reach by events. Each is
	// restored with a clone of its Ctx and deduplicated like any other
	// configuration. A seed that fails to restore is a Problem with the
	// seed's Snapshot, a zero Event and the Restore error.
	From []Seed[State, Ctx]
	// Invariant, when set, is checked on the machine Start reaches, on each
	// seed, and after every event that succeeded, even when the
	// configuration it reached was seen before, since its context may
	// differ. A failure is a Problem whose Err wraps ErrInvariant.
	Invariant func(v fsm.View[State], c Ctx) error
	// Observer, when set, is given to every machine Exhaust makes, to watch
	// each microstep. Restoring a machine runs no microsteps.
	Observer fsm.Observer[State, Event]
}

// Exhaust explores the configurations a definition can reach from the machine
// that Start gives, and from Exploration.From, breadth first, given the
// contexts the events produce. In each it restores a machine and fires every
// event, recording each error as a Problem (fsm's ErrAmbiguous, ErrConflict
// and ErrUnhandled among them), and queues each new configuration, with its
// context, that the event reaches. The order of configurations and events
// makes the result deterministic.
func Exhaust[State, Kind comparable, Event fsm.HasKind[Kind], Ctx fsm.Cloner[Ctx], Effect any](
	def *fsm.Definition[State, Kind, Event, Ctx, Effect], x *Exploration[State, Event, Ctx]) *Report[State, Event] {
	ex := &explorer[State, Kind, Event, Ctx, Effect]{
		def: def, x: x, seen: map[string]bool{}, broken: map[string]bool{}, visited: map[State]bool{}, report: &Report[State, Event]{},
		index: map[State]uint64{},
	}
	if x.Observer != nil {
		ex.opts = &fsm.Options[State, Event]{Observer: x.Observer}
	}
	if x.NewCtx != nil || len(x.From) == 0 {
		m := def.New(x.NewCtx(), ex.opts)
		if _, err := m.Start(context.Background(), x.Start); err != nil {
			ex.report.Problems = append(ex.report.Problems, Problem[State, Event]{Event: x.Start, Err: err})
			if len(x.From) == 0 {
				return ex.report
			}
		} else {
			ex.enqueue(m, nil, x.Start)
		}
	}
	for _, s := range x.From {
		m, err := def.Restore(s.Ctx.Clone(), s.Snapshot, ex.opts)
		if err != nil {
			ex.report.Problems = append(ex.report.Problems, Problem[State, Event]{Snapshot: s.Snapshot, Err: err})
			continue
		}
		var none Event
		ex.enqueue(m, nil, none)
	}
	for n := 0; len(ex.queue) > 0 && (x.Limit <= 0 || n < x.Limit); n++ {
		it := ex.queue[0]
		ex.queue = ex.queue[1:]
		ex.visit(it)
		ex.fireAll(it)
	}
	return ex.report
}

// AssertExhaustive fails t for each Problem Exhaust finds that none of
// x.Allow accepts, and for each state in x.Reach that wasn't visited. It
// returns true when there were none.
func AssertExhaustive[State, Kind comparable, Event fsm.HasKind[Kind], Ctx fsm.Cloner[Ctx], Effect any](
	t testing.TB, def *fsm.Definition[State, Kind, Event, Ctx, Effect], x *Exploration[State, Event, Ctx]) bool {
	t.Helper()
	ok := true
	r := Exhaust(def, x)
	for _, p := range r.Problems {
		if allowed(x.Allow, p) {
			continue
		}
		ok = false
		leaves := []State(nil)
		if p.Snapshot != nil {
			leaves = p.Snapshot.Leaves
		}
		t.Errorf("event %v in %v: %v", p.Event, leaves, p.Err)
	}
	seen := map[State]bool{}
	for _, s := range r.Visited {
		seen[s] = true
	}
	for _, s := range x.Reach {
		if !seen[s] {
			ok = false
			t.Errorf("state %v was never visited", s)
		}
	}
	return ok
}

func allowed[State comparable, Event any](allow []func(Problem[State, Event]) bool, p Problem[State, Event]) bool {
	for _, f := range allow {
		if f(p) {
			return true
		}
	}
	return false
}

// IsUnhandled is an allow func for AssertExhaustive: it accepts the problems
// that are an ErrUnhandled.
func IsUnhandled[State comparable, Event any](p Problem[State, Event]) bool {
	return errors.Is(p.Err, fsm.ErrUnhandled)
}

// item is a configuration with the context it was reached with.
type item[S comparable, C any] struct {
	snap *fsm.Snapshot[S]
	ctx  C
}

type explorer[S, K comparable, E fsm.HasKind[K], C fsm.Cloner[C], F any] struct {
	def  *fsm.Definition[S, K, E, C, F]
	x    *Exploration[S, E, C]
	opts *fsm.Options[S, E]
	seen map[string]bool
	// broken holds the keys of configurations whose invariant failure was
	// reported, so each is reported once.
	broken  map[string]bool
	visited map[S]bool
	queue   []item[S, C]
	report  *Report[S, E]
	// index numbers each state in first-seen order, and names holds each
	// state's text, formatted once, for the canonical order of leaves.
	index map[S]uint64
	names []string
}

// enqueue checks the invariant on the machine, then queues its configuration,
// unless its key was seen. from is the configuration ev was fired in, or nil
// for Start and the seeds.
func (x *explorer[S, K, E, C, F]) enqueue(m *fsm.Machine[S, K, E, C, F], from *fsm.Snapshot[S], ev E) {
	n := x.normalise(m.Snapshot())
	ctx := m.Context().Clone()
	k := x.key(n)
	if x.x.Key != nil {
		// The structured part of the key is self-delimiting, so appending the
		// context's key cannot collide with another configuration's.
		k += x.x.Key(ctx)
	}
	if x.x.Invariant != nil && !x.broken[k] {
		if err := x.x.Invariant(m, ctx); err != nil {
			x.broken[k] = true
			if from == nil {
				from = n
			}
			x.report.Problems = append(x.report.Problems, Problem[S, E]{
				Snapshot: from, Event: ev, Reached: n, Err: fmt.Errorf("%w: %w", ErrInvariant, err),
			})
		}
	}
	if !x.seen[k] {
		x.seen[k] = true
		x.queue = append(x.queue, item[S, C]{snap: n, ctx: ctx})
	}
}

func (x *explorer[S, K, E, C, F]) mark(s S) {
	if !x.visited[s] {
		x.visited[s] = true
		x.report.Visited = append(x.report.Visited, s)
	}
}

func (x *explorer[S, K, E, C, F]) visit(it item[S, C]) {
	for _, s := range it.snap.Leaves {
		x.mark(s)
	}
	if len(x.x.Reach) == 0 {
		return // the leaves are all a Report needs
	}
	m, err := x.def.Restore(it.ctx.Clone(), it.snap, x.opts)
	if err != nil {
		return
	}
	for _, s := range x.x.Reach {
		if m.Is(s) {
			x.mark(s)
		}
	}
}

func (x *explorer[S, K, E, C, F]) fireAll(it item[S, C]) {
	events := x.x.Events
	if x.x.EventsFor != nil {
		events = append(slices.Clip(events), x.x.EventsFor(it.ctx.Clone())...)
	}
	for _, ev := range events {
		m, err := x.def.Restore(it.ctx.Clone(), it.snap, x.opts)
		if err == nil {
			_, err = m.Fire(context.Background(), ev)
		}
		if err != nil {
			x.report.Problems = append(x.report.Problems, Problem[S, E]{Snapshot: it.snap, Event: ev, Err: err})
			continue
		}
		x.enqueue(m, it.snap, ev)
	}
}

// id numbers a state the first time it is seen.
func (x *explorer[S, K, E, C, F]) id(s S) uint64 {
	i, ok := x.index[s]
	if !ok {
		i = uint64(len(x.names))
		x.index[s] = i
		x.names = append(x.names, fmt.Sprint(s))
	}
	return i
}

// sortIDs copies ids in text order, so the order of a report does not depend
// on the order states were first seen in.
func (x *explorer[S, K, E, C, F]) sortIDs(ids []S) []S {
	type entry struct {
		s S
		i uint64
	}
	es := make([]entry, len(ids))
	for j, s := range ids {
		es[j] = entry{s, x.id(s)}
	}
	sort.Slice(es, func(a, b int) bool {
		return x.names[es[a].i] < x.names[es[b].i]
	})
	out := make([]S, len(ids))
	for j, e := range es {
		out[j] = e.s
	}
	return out
}

// normalise copies a snapshot with its leaves and history in a canonical
// order, so equal configurations compare equal.
func (x *explorer[S, K, E, C, F]) normalise(s *fsm.Snapshot[S]) *fsm.Snapshot[S] {
	n := &fsm.Snapshot[S]{Leaves: x.sortIDs(s.Leaves)}
	if len(s.History) > 0 {
		n.History = make(map[S][]S, len(s.History))
		for p, ids := range s.History {
			n.History[p] = x.sortIDs(ids)
		}
	}
	return n
}

// key encodes a normalised snapshot as state indices, so no state is
// formatted per configuration.
func (x *explorer[S, K, E, C, F]) key(n *fsm.Snapshot[S]) string {
	b := x.appendIDs(nil, n.Leaves)
	parents := make([]uint64, 0, len(n.History))
	byIndex := make(map[uint64]S, len(n.History))
	for p := range n.History {
		i := x.id(p)
		parents = append(parents, i)
		byIndex[i] = p
	}
	slices.Sort(parents)
	b = binary.AppendUvarint(b, uint64(len(parents)))
	for _, i := range parents {
		b = binary.AppendUvarint(b, i)
		b = x.appendIDs(b, n.History[byIndex[i]])
	}
	return string(b)
}

func (x *explorer[S, K, E, C, F]) appendIDs(b []byte, ids []S) []byte {
	b = binary.AppendUvarint(b, uint64(len(ids)))
	for _, s := range ids {
		b = binary.AppendUvarint(b, x.index[s])
	}
	return b
}
