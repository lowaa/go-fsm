package fsmtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/lowaa/go-fsm"
)

// Problem is one event that an explored configuration did not handle cleanly:
// the configuration it was fired in, the event, and the error it gave.
// Snapshot is nil when Start itself failed.
type Problem[State comparable, Event any] struct {
	Snapshot *fsm.Snapshot[State]
	Event    Event
	Err      error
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

// Exploration is what Exhaust explores from, and what AssertExhaustive
// accepts.
type Exploration[State comparable, Event, Ctx any] struct {
	// NewCtx makes the context the first machine starts with. Each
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
}

// Exhaust explores the configurations a definition can reach from the machine
// that Start gives, breadth first, given the contexts the events produce. In
// each it restores a machine and fires every event, recording each error as a
// Problem (fsm's ErrAmbiguous, ErrConflict and ErrUnhandled among them), and
// queues each new configuration, with its context, that the event reaches.
// The order of configurations and events makes the result deterministic.
func Exhaust[State, Kind comparable, Event fsm.HasKind[Kind], Ctx fsm.Cloner[Ctx], Effect any](
	def *fsm.Definition[State, Kind, Event, Ctx, Effect], x *Exploration[State, Event, Ctx]) *Report[State, Event] {
	ex := &explorer[State, Kind, Event, Ctx, Effect]{def: def, x: x, seen: map[string]bool{}, visited: map[State]bool{}, report: &Report[State, Event]{}}
	m := def.New(x.NewCtx(), nil)
	if _, err := m.Start(context.Background(), x.Start); err != nil {
		ex.report.Problems = append(ex.report.Problems, Problem[State, Event]{Event: x.Start, Err: err})
		return ex.report
	}
	ex.enqueue(m)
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
	def     *fsm.Definition[S, K, E, C, F]
	x       *Exploration[S, E, C]
	seen    map[string]bool
	visited map[S]bool
	queue   []item[S, C]
	report  *Report[S, E]
}

// enqueue queues the machine's configuration, unless its key was seen.
func (x *explorer[S, K, E, C, F]) enqueue(m *fsm.Machine[S, K, E, C, F]) {
	n := normalise(m.Snapshot())
	ctx := m.Context().Clone()
	k := key(n)
	if x.x.Key != nil {
		k += "|" + x.x.Key(ctx)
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
	m, err := x.def.Restore(it.ctx.Clone(), it.snap, nil)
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
		m, err := x.def.Restore(it.ctx.Clone(), it.snap, nil)
		if err == nil {
			_, err = m.Fire(context.Background(), ev)
		}
		if err != nil {
			x.report.Problems = append(x.report.Problems, Problem[S, E]{Snapshot: it.snap, Event: ev, Err: err})
			continue
		}
		x.enqueue(m)
	}
}

func sortedStrings[S comparable](ids []S) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = fmt.Sprint(id)
	}
	sort.Strings(out)
	return out
}

// normalise copies a snapshot with its leaves and history in a canonical
// order, so equal configurations compare equal.
func normalise[S comparable](s *fsm.Snapshot[S]) *fsm.Snapshot[S] {
	sortIDs := func(ids []S) []S {
		out := append([]S(nil), ids...)
		sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i]) < fmt.Sprint(out[j]) })
		return out
	}
	n := &fsm.Snapshot[S]{Leaves: sortIDs(s.Leaves)}
	if len(s.History) > 0 {
		n.History = map[S][]S{}
		for p, ids := range s.History {
			n.History[p] = sortIDs(ids)
		}
	}
	return n
}

func key[S comparable](n *fsm.Snapshot[S]) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%q", sortedStrings(n.Leaves))
	hist := make([]string, 0, len(n.History))
	for p, ids := range n.History {
		hist = append(hist, fmt.Sprintf("%v=%q", p, sortedStrings(ids)))
	}
	sort.Strings(hist)
	fmt.Fprintf(&b, "|%q", hist)
	return b.String()
}
