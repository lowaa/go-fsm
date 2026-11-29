package fsmtest

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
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
	// Workers is how many goroutines fire events at once: 0 is
	// runtime.GOMAXPROCS(0), and 1 explores on the calling goroutine alone.
	// The Report is the same whatever the number. With more than one, the
	// definition's guards and actions and the context's Clone run on several
	// goroutines at once, each on a context of its own, so they mustn't share
	// anything mutable; and the Observer is called one call at a time, but
	// in no fixed order. Key, EventsFor and Invariant are always called on
	// the calling goroutine, in exploration order.
	Workers int
}

// Exhaust explores the configurations a definition can reach from the machine
// that Start gives, and from Exploration.From, breadth first, given the
// contexts the events produce. In each it restores a machine and fires every
// event, recording each error as a Problem (fsm's ErrAmbiguous, ErrConflict
// and ErrUnhandled among them), and queues each new configuration, with its
// context, that the event reaches. The order of configurations and events
// makes the result deterministic.
//
// It explores a level of the search at a time: the events are fired on
// Exploration.Workers goroutines, and their outcomes then merged in order,
// as one goroutine exploring would, so the Report doesn't depend on how many
// there are.
func Exhaust[State, Kind comparable, Event fsm.HasKind[Kind], Ctx fsm.Cloner[Ctx], Effect any](
	def *fsm.Definition[State, Kind, Event, Ctx, Effect], x *Exploration[State, Event, Ctx]) *Report[State, Event] {
	ex := &explorer[State, Kind, Event, Ctx, Effect]{
		def: def, x: x, seen: map[string]bool{}, broken: map[string]bool{}, visited: map[State]bool{}, report: &Report[State, Event]{},
		index: map[State]uint64{},
	}
	ex.numberStates()
	ex.workers = x.Workers
	if ex.workers <= 0 {
		ex.workers = runtime.GOMAXPROCS(0)
	}
	if x.Observer != nil {
		obs := x.Observer
		if ex.workers > 1 {
			obs = &lockedObserver[State, Event]{obs: obs}
		}
		ex.opts = &fsm.Options[State, Event]{Observer: obs}
	}
	if x.NewCtx != nil || len(x.From) == 0 {
		m := def.New(x.NewCtx(), ex.opts)
		if _, err := m.Start(context.Background(), x.Start); err != nil {
			ex.report.Problems = append(ex.report.Problems, Problem[State, Event]{Event: x.Start, Err: err})
			if len(x.From) == 0 {
				return ex.report
			}
		} else {
			ex.enqueue(ex.outcomeOf(m), nil, x.Start)
		}
	}
	for _, s := range x.From {
		m, err := def.Restore(s.Ctx.Clone(), s.Snapshot, ex.opts)
		if err != nil {
			ex.report.Problems = append(ex.report.Problems, Problem[State, Event]{Snapshot: s.Snapshot, Err: err})
			continue
		}
		var none Event
		ex.enqueue(ex.outcomeOf(m), nil, none)
	}
	for n := 0; len(ex.queue) > 0 && (x.Limit <= 0 || n < x.Limit); {
		level := ex.queue
		if x.Limit > 0 {
			level = level[:min(len(level), x.Limit-n)]
		}
		ex.queue = nil
		ex.level(level)
		n += len(level)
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
	// workers is how many goroutines fire events at once.
	workers int
	seen    map[string]bool
	// broken holds the keys of configurations whose invariant failure was
	// reported, so each is reported once.
	broken  map[string]bool
	visited map[S]bool
	queue   []item[S, C]
	report  *Report[S, E]
	// index numbers each state by its rank in text order. It is set before
	// the exploration begins, and only read after, by the workers too.
	index map[S]uint64
}

// outcome is what firing one event in a configuration gave: the machine's
// configuration, normalised, with its key, and its context; or the error.
// view is the machine, kept only for an Invariant.
type outcome[S comparable, C any] struct {
	snap *fsm.Snapshot[S]
	key  string
	ctx  C
	view fsm.View[S]
	err  error
}

// outcomeOf reads what the machine reached. It runs on the workers, which
// share the explorer's state numbering, but only read it.
func (x *explorer[S, K, E, C, F]) outcomeOf(m *fsm.Machine[S, K, E, C, F]) outcome[S, C] {
	n := x.normalise(m.Snapshot())
	o := outcome[S, C]{snap: n, key: x.key(n), ctx: m.Context().Clone()}
	if x.x.Invariant != nil {
		o.view = m
	}
	return o
}

// explored is one configuration's exploration: which Reach states it has
// active, and each event's outcome, in order.
type explored[S comparable, E, C any] struct {
	events   []E
	reached  []bool
	outcomes []outcome[S, C]
}

// level explores a level of the search: the events fired on the workers,
// then each configuration's outcomes merged in order, which is all that
// touches the explorer's state.
func (x *explorer[S, K, E, C, F]) level(items []item[S, C]) {
	work := make([]explored[S, E, C], len(items))
	for i, it := range items {
		work[i].events = x.x.Events
		if x.x.EventsFor != nil {
			work[i].events = append(slices.Clip(x.x.Events), x.x.EventsFor(it.ctx.Clone())...)
		}
	}
	x.parallel(len(items), func(i int) { x.explore(items[i], &work[i]) })
	for i, it := range items {
		x.merge(it, &work[i])
	}
}

// parallel calls fn for each of 0..n-1, on up to x.workers goroutines.
func (x *explorer[S, K, E, C, F]) parallel(n int, fn func(i int)) {
	workers := min(x.workers, n)
	if workers <= 1 {
		for i := range n {
			fn(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < n; i = int(next.Add(1) - 1) {
				fn(i)
			}
		})
	}
	wg.Wait()
}

// explore fires each event in a machine restored to it. It runs on a worker,
// so it touches nothing of the explorer's but what it was given.
func (x *explorer[S, K, E, C, F]) explore(it item[S, C], w *explored[S, E, C]) {
	if len(x.x.Reach) > 0 {
		if m, err := x.def.Restore(it.ctx.Clone(), it.snap, x.opts); err == nil {
			w.reached = make([]bool, len(x.x.Reach))
			for j, s := range x.x.Reach {
				w.reached[j] = m.Is(s)
			}
		}
	}
	w.outcomes = make([]outcome[S, C], len(w.events))
	for j, ev := range w.events {
		m, err := x.def.Restore(it.ctx.Clone(), it.snap, x.opts)
		if err == nil {
			_, err = m.Fire(context.Background(), ev)
		}
		if err != nil {
			w.outcomes[j].err = err
			continue
		}
		w.outcomes[j] = x.outcomeOf(m)
	}
}

// merge records a configuration's exploration, as one goroutine would have
// as it went.
func (x *explorer[S, K, E, C, F]) merge(it item[S, C], w *explored[S, E, C]) {
	for _, s := range it.snap.Leaves {
		x.mark(s)
	}
	for j, on := range w.reached {
		if on {
			x.mark(x.x.Reach[j])
		}
	}
	for j, ev := range w.events {
		o := w.outcomes[j]
		if o.err != nil {
			x.report.Problems = append(x.report.Problems, Problem[S, E]{Snapshot: it.snap, Event: ev, Err: o.err})
			continue
		}
		x.enqueue(o, it.snap, ev)
	}
}

// enqueue checks the invariant on an outcome, then queues its configuration,
// unless its key was seen. from is the configuration ev was fired in, or nil
// for Start and the seeds.
func (x *explorer[S, K, E, C, F]) enqueue(o outcome[S, C], from *fsm.Snapshot[S], ev E) {
	n, k := o.snap, o.key
	if x.x.Key != nil {
		// The structured part of the key is self-delimiting, so appending the
		// context's key cannot collide with another configuration's.
		k += x.x.Key(o.ctx)
	}
	if x.x.Invariant != nil && !x.broken[k] {
		if err := x.x.Invariant(o.view, o.ctx); err != nil {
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
		x.queue = append(x.queue, item[S, C]{snap: n, ctx: o.ctx})
	}
}

func (x *explorer[S, K, E, C, F]) mark(s S) {
	if !x.visited[s] {
		x.visited[s] = true
		x.report.Visited = append(x.report.Visited, s)
	}
}

// lockedObserver lets the workers share an Observer, one call at a time.
type lockedObserver[S comparable, E any] struct {
	mu  sync.Mutex
	obs fsm.Observer[S, E]
}

func (l *lockedObserver[S, E]) Microstep(ev E, transitions []string, from, to *fsm.Snapshot[S]) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.obs.Microstep(ev, transitions, from, to)
}

func (l *lockedObserver[S, E]) Dropped(ev E, unhandled bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.obs.Dropped(ev, unhandled)
}

// numberStates gives each state its rank in text order, once, so sorting by
// it puts a report in the order printing the states would, and the workers
// can normalise and key configurations without changing anything shared.
func (x *explorer[S, K, E, C, F]) numberStates() {
	type named struct {
		s    S
		name string
	}
	all := x.def.States()
	ns := make([]named, len(all))
	for i, s := range all {
		ns[i] = named{s, fmt.Sprint(s)}
	}
	sort.SliceStable(ns, func(a, b int) bool { return ns[a].name < ns[b].name })
	for i, n := range ns {
		x.index[n.s] = uint64(i)
	}
}

// sortIDs copies ids in text order, so the order of a report does not depend
// on the order the states were declared in.
func (x *explorer[S, K, E, C, F]) sortIDs(ids []S) []S {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b S) int { return cmp.Compare(x.index[a], x.index[b]) })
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
		i := x.index[p]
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
