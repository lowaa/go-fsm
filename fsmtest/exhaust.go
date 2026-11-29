package fsmtest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/lowaa/go-fsm"
)

// Problem is one event that a reachable configuration did not handle cleanly:
// the configuration it was fired in, the event, and the error it gave.
type Problem[State comparable, Event any] struct {
	Snapshot *fsm.Snapshot[State]
	Event    Event
	Err      error
}

// Exploration is what Exhaust explores from, and what AssertExhaustive
// accepts.
type Exploration[State comparable, Event, Ctx any] struct {
	// NewCtx makes the context for each machine explored. Only the active
	// states and the history are part of a configuration; the context isn't,
	// and guards read it, so the exploration is relative to what NewCtx
	// returns: a guard that needs another context to pass isn't explored.
	NewCtx func() Ctx
	// Start is the event the first machine starts with.
	Start Event
	// Events are fired in every configuration reached.
	Events []Event
	// Limit stops the exploration after that many configurations, when > 0.
	Limit int
	// Allow lists the problems AssertExhaustive accepts, for example
	// IsUnhandled for events some states deliberately don't handle.
	Allow []func(Problem[State, Event]) bool
}

// Exhaust explores the configurations a definition can reach, breadth first,
// from the machine that Start gives. In each it restores a machine and fires
// every event, recording each error as a Problem (fsm's ErrAmbiguous,
// ErrConflict and ErrUnhandled among them), and queues each new configuration
// the event reaches. The order of configurations and events makes the result
// deterministic.
func Exhaust[S, K comparable, E fsm.HasKind[K], C fsm.Cloner[C], F any](
	def *fsm.Definition[S, K, E, C, F], x *Exploration[S, E, C]) []Problem[S, E] {
	ex := &explorer[S, K, E, C, F]{def: def, newCtx: x.NewCtx, events: x.Events, seen: map[string]bool{}}
	m := def.New(x.NewCtx(), nil)
	if _, err := m.Start(context.Background(), x.Start); err != nil {
		return []Problem[S, E]{{Event: x.Start, Err: err}}
	}
	ex.enqueue(m.Snapshot())
	for n := 0; len(ex.queue) > 0 && (x.Limit <= 0 || n < x.Limit); n++ {
		snap := ex.queue[0]
		ex.queue = ex.queue[1:]
		ex.fireAll(snap)
	}
	return ex.problems
}

// AssertExhaustive fails t for each Problem Exhaust finds that none of
// x.Allow accepts. It returns true when there were none.
func AssertExhaustive[S, K comparable, E fsm.HasKind[K], C fsm.Cloner[C], F any](
	t testing.TB, def *fsm.Definition[S, K, E, C, F], x *Exploration[S, E, C]) bool {
	t.Helper()
	ok := true
	for _, p := range Exhaust(def, x) {
		if allowed(x.Allow, p) {
			continue
		}
		ok = false
		leaves := []S(nil)
		if p.Snapshot != nil {
			leaves = p.Snapshot.Leaves
		}
		t.Errorf("event %v in %v: %v", p.Event, leaves, p.Err)
	}
	return ok
}

func allowed[S comparable, E any](allow []func(Problem[S, E]) bool, p Problem[S, E]) bool {
	for _, f := range allow {
		if f(p) {
			return true
		}
	}
	return false
}

// IsUnhandled is an allow func for AssertExhaustive: it accepts the problems
// that are an ErrUnhandled.
func IsUnhandled[S comparable, E any](p Problem[S, E]) bool {
	return errors.Is(p.Err, fsm.ErrUnhandled)
}

type explorer[S, K comparable, E fsm.HasKind[K], C fsm.Cloner[C], F any] struct {
	def      *fsm.Definition[S, K, E, C, F]
	newCtx   func() C
	events   []E
	seen     map[string]bool
	queue    []*fsm.Snapshot[S]
	problems []Problem[S, E]
}

func (x *explorer[S, K, E, C, F]) enqueue(snap *fsm.Snapshot[S]) {
	n := normalise(snap)
	if k := key(n); !x.seen[k] {
		x.seen[k] = true
		x.queue = append(x.queue, n)
	}
}

func (x *explorer[S, K, E, C, F]) fireAll(snap *fsm.Snapshot[S]) {
	for _, ev := range x.events {
		m, err := x.def.Restore(x.newCtx(), snap, nil)
		if err == nil {
			_, err = m.Fire(context.Background(), ev)
		}
		if err != nil {
			x.problems = append(x.problems, Problem[S, E]{Snapshot: snap, Event: ev, Err: err})
			continue
		}
		x.enqueue(m.Snapshot())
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
