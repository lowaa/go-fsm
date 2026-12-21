package charttest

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

	"github.com/lowaa/go-statechart"
)

// Problem is something an exploration found wrong. Its Kind says which, and
// what its fields hold.
type Problem[State comparable, Event any] struct {
	Kind ProblemKind
	// Snapshot is the configuration the Event was fired in. For a seed that
	// failed to restore it's the seed's; for Start's failure it's nil; for an
	// invariant failure at Start or at a seed, or a step or fallback failure
	// at Start, it's the configuration reached.
	Snapshot *statechart.Snapshot[State]
	// Event is the event fired, Start's for Start, or the zero Event for a
	// seed.
	Event Event
	Err   error
	// Reached is the configuration that broke the rule, for an Invariant, a
	// StepFailed or a Fallback problem; nil otherwise.
	Reached *statechart.Snapshot[State]
	// Seed is the index in Exploration.From of the seed whose exploration
	// found the problem, or -1 for Start's. Each configuration is explored
	// once, by whichever path reached it first.
	Seed int
}

// ProblemKind says what a Problem is.
type ProblemKind int

const (
	// Fired is an event that failed in an explored configuration: its Err
	// wraps the engine's error, such as statechart.ErrUnhandled, or statechart.ErrCommit
	// for a refusal by Exploration.OnCommit.
	Fired ProblemKind = iota
	// StartFailed is Start failing.
	StartFailed
	// SeedFailed is a seed that didn't restore.
	SeedFailed
	// Invariant is a failed Exploration.Invariant, its Err wrapping
	// ErrInvariant. Each configuration that breaks it is reported once, by
	// the first event found to reach it.
	Invariant
	// StepFailed is a failed Exploration.Step, its Err wrapping ErrStep.
	StepFailed
	// Fallback is an event one of whose microsteps took a transition from a
	// proper ancestor of another's source, its Err wrapping ErrFallback. As
	// each active leaf's search stops at its first candidate, the outer one
	// was reached from another region's leaf: a fallback declared above a
	// parallel state, running beside the region's own transition. Each pair
	// of transitions an event takes is a problem of its own, in the order
	// taken, reported even when a later microstep of its Fire failed, and for
	// every event that takes it; AssertExhaustive prints each pair once.
	Fallback
)

func (k ProblemKind) String() string {
	switch k {
	case Fired:
		return "fired"
	case StartFailed:
		return "start failed"
	case SeedFailed:
		return "seed failed"
	case Invariant:
		return "invariant"
	case StepFailed:
		return "step failed"
	case Fallback:
		return "fallback"
	default:
		return fmt.Sprintf("ProblemKind(%d)", int(k))
	}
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
	// Configurations is how many configurations had their events fired,
	// and Events how many events were fired in them, Start not included:
	// the exploration's size.
	Configurations, Events int
	// Truncated is set when Exploration.Limit stopped the exploration with
	// configurations still to explore, so it isn't exhaustive.
	Truncated bool
}

// Unvisited is the states of reach the exploration never had active, in
// reach's order: what AssertExhaustive fails on, for a test that reads the
// Report itself.
func (r *Report[State, Event]) Unvisited(reach []State) []State {
	var out []State
	for _, s := range reach {
		if !slices.Contains(r.Visited, s) {
			out = append(out, s)
		}
	}
	return out
}

// ErrInvariant is wrapped by the Err of a Problem for an Exploration.Invariant
// that failed, and ErrStep for an Exploration.Step, so an Allow func can tell
// them apart. IsUnhandled accepts neither.
var (
	ErrInvariant = errors.New("charttest: invariant failed")
	ErrStep      = errors.New("charttest: step check failed")
	// ErrFallback is wrapped by a Fallback problem's Err.
	ErrFallback = errors.New("charttest: a transition above a parallel state ran beside a region's own")
)

// Step is one event an exploration fired, and what came of it, for
// Exploration.Step.
type Step[State comparable, Event, Ctx, Effect any] struct {
	// Start is set for Start's step, whose From is the empty snapshot, as a
	// Commit's is.
	Start bool
	// From is the configuration the event was fired in.
	From  *statechart.Snapshot[State]
	Event Event
	// Effects are what the Fire, or Start, returned, those of the events its
	// actions raised included.
	Effects []Effect
	// To is the machine the step left, and Ctx a copy of its context.
	To  statechart.View[State]
	Ctx Ctx
}

// Seed is a configuration to explore from, with the context it has.
type Seed[State comparable, Ctx any] struct {
	Snapshot *statechart.Snapshot[State]
	Ctx      Ctx
}

// Exploration is what Exhaust explores from, and what AssertExhaustive
// accepts.
type Exploration[State comparable, Event, Ctx, Effect any] struct {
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
	// Start is the event the first machine starts with. The zero Event will
	// do, as Machine.Start never asks its kind.
	Start Event
	// Events are fired in every configuration reached.
	Events []Event
	// EventsFor, when set, adds events derived from each configuration's
	// context, fired after Events: for events whose fields must match the
	// context to be current, such as an attempt number or a timer's
	// generation, so both their current and their stale forms are explored.
	EventsFor func(c Ctx) []Event
	// Limit stops the exploration after that many configurations, when > 0.
	// AssertExhaustive fails an exploration it cut short, unless
	// AllowTruncated is set.
	Limit          int
	AllowTruncated bool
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
	// differ. A failure is a Problem whose Err wraps ErrInvariant. c is the
	// context the exploration goes on with, so the invariant must not change
	// it.
	Invariant func(v statechart.View[State], c Ctx) error
	// Step, when set, is checked after every event that succeeded, Start's
	// included, with the event and the effects it gave: for rules about what
	// a step does rather than where it lands, such as "no step emits Finish
	// twice". It isn't given the seeds, which no event reached. A failure is
	// a Problem whose Err wraps ErrStep.
	Step func(s *Step[State, Event, Ctx, Effect]) error
	// OnCommit, when set, is the commit hook of every machine Exhaust makes,
	// to run the owner's hook, such as its mapping from a commit to a stored
	// row, on every explored step. An error refuses the commit, as it would
	// in the owner, and is a Problem wrapping statechart.ErrCommit. With several
	// workers it's called in no fixed order, so for the report to be the same
	// whatever their number, the hook must decide from its own commit only,
	// not from the calls before it.
	OnCommit statechart.CommitFunc[State, Event, Ctx]
	// Observer, when set, is given to every machine Exhaust makes, to watch
	// each microstep. Restoring a machine runs no microsteps.
	Observer statechart.Observer[State, Event]
	// Workers is how many goroutines fire events at once: 0 or less is
	// runtime.GOMAXPROCS(0), and 1 explores on the calling goroutine alone,
	// one configuration at a time, as Exhaust did before it had workers.
	// The Report is the same whatever the number.
	//
	// With more than one, the definition's guards and actions and the
	// context's Clone run on several goroutines at once, each on a context of
	// its own, and the same Event value is fired in several configurations at
	// once: none of them may change anything they share, such as a map in an
	// event. The Observer and OnCommit are called one call at a time, in no
	// fixed order. A
	// panic or t.FailNow in a guard or action reaches the caller as it would
	// with one worker. Key, EventsFor, Invariant and Step are always called
	// on the calling goroutine, each in exploration order, but a batch of
	// configurations at a time: EventsFor for the batch, then its events,
	// then Key, Invariant and Step for their outcomes.
	Workers int
}

// Exhaust explores the configurations a definition can reach from the machine
// that Start gives, and from Exploration.From, breadth first, given the
// contexts the events produce. In each it restores a machine and fires every
// event, recording each error as a Problem (statechart's ErrAmbiguous, ErrConflict
// and ErrUnhandled among them), and queues each new configuration, with its
// context, that the event reaches. The order of configurations and events
// makes the result deterministic.
//
// It explores a level of the search at a time: the events are fired on
// Exploration.Workers goroutines, and their outcomes then merged in order,
// as one goroutine exploring would, so the Report doesn't depend on how many
// there are.
func Exhaust[State, Kind comparable, Event statechart.HasKind[Kind], Ctx statechart.Cloner[Ctx], Effect any](
	def *statechart.Definition[State, Kind, Event, Ctx, Effect], x *Exploration[State, Event, Ctx, Effect]) *Report[State, Event] {
	ex := &explorer[State, Kind, Event, Ctx, Effect]{
		def: def, x: x, seen: map[string]bool{}, broken: map[string]bool{}, visited: map[State]bool{}, report: &Report[State, Event]{},
		index: map[State]uint64{},
	}
	if x.NewCtx == nil && len(x.From) == 0 {
		panic("charttest: an Exploration needs NewCtx, to start from Start, or seeds in From")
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
		ex.opts = &statechart.Options[State, Event]{Observer: obs}
		ex.observer = obs
	}
	ex.hook = x.OnCommit
	if ex.hook != nil && ex.workers > 1 {
		ex.hook = serialised(x.OnCommit)
	}
	if !ex.start() {
		return ex.report
	}
	for n := 0; len(ex.queue) > 0 && (x.Limit <= 0 || n < x.Limit); {
		level := ex.queue
		if x.Limit > 0 {
			level = level[:min(len(level), x.Limit-n)]
		}
		// The rest of a level cut short is dropped, unexplored.
		ex.report.Truncated = len(level) < len(ex.queue)
		ex.queue = nil
		ex.level(level)
		n += len(level)
	}
	ex.report.Truncated = ex.report.Truncated || len(ex.queue) > 0
	return ex.report
}

// start queues the configuration Start reaches and the seeds, and reports
// whether there's anything to explore.
func (x *explorer[S, K, E, C, F]) start() bool {
	if x.x.NewCtx != nil {
		fb := x.fallbacks()
		m := x.def.New(x.x.NewCtx(), fb.opts)
		m.OnCommit(x.hook)
		res, err := m.Start(context.Background(), x.x.Start)
		src := source[S, E]{ev: x.x.Start, fired: true, seed: -1}
		if err == nil {
			o := x.outcomeOf(m, res.Effects)
			o.fallback = fb.found
			x.reportFallback(o, src)
			x.enqueue(o, src)
		} else {
			// A microstep that took a fallback committed, so the machine
			// started, and has a configuration to report it at.
			if len(fb.found) > 0 {
				x.reportFallback(outcome[S, C, F]{snap: x.normalise(m.Snapshot()), fallback: fb.found}, src)
			}
			x.report.Problems = append(x.report.Problems, Problem[S, E]{Kind: StartFailed, Event: x.x.Start, Err: err, Seed: -1})
			if len(x.x.From) == 0 {
				return false
			}
		}
	}
	for i, s := range x.x.From {
		m, err := x.def.Restore(s.Ctx.Clone(), s.Snapshot, x.opts)
		if err != nil {
			x.report.Problems = append(x.report.Problems, Problem[S, E]{Kind: SeedFailed, Snapshot: s.Snapshot, Err: err, Seed: i})
			continue
		}
		x.enqueue(x.outcomeOf(m, nil), source[S, E]{seed: i})
	}
	return true
}

// serialised makes a commit hook the workers can share, one call at a time.
func serialised[S comparable, E, C any](f statechart.CommitFunc[S, E, C]) statechart.CommitFunc[S, E, C] {
	var mu sync.Mutex
	return func(ctx context.Context, c *statechart.Commit[S, E, C]) error {
		mu.Lock()
		defer mu.Unlock()
		return f(ctx, c)
	}
}

// AssertExhaustive fails t for each Problem Exhaust finds that none of
// x.Allow accepts, and for each state in x.Reach that wasn't visited. It
// returns true when there were none.
func AssertExhaustive[State, Kind comparable, Event statechart.HasKind[Kind], Ctx statechart.Cloner[Ctx], Effect any](
	t testing.TB, def *statechart.Definition[State, Kind, Event, Ctx, Effect], x *Exploration[State, Event, Ctx, Effect]) bool {
	t.Helper()
	ok := true
	r := Exhaust(def, x)
	// A trap in one region is found in every configuration of the others,
	// so a pair is printed once, by its first occurrence that isn't allowed.
	printed := map[string]bool{}
	for _, p := range r.Problems {
		if allowed(x.Allow, p) {
			continue
		}
		ok = false
		if p.Kind == Fallback {
			if printed[p.Err.Error()] {
				continue
			}
			printed[p.Err.Error()] = true
		}
		leaves := []State(nil)
		if p.Snapshot != nil {
			leaves = p.Snapshot.Leaves
		}
		if p.Reached != nil {
			t.Errorf("event %v in %v, reaching %v: %v", p.Event, leaves, p.Reached.Leaves, p.Err)
		} else {
			t.Errorf("event %v in %v: %v", p.Event, leaves, p.Err)
		}
	}
	if r.Truncated && !x.AllowTruncated {
		ok = false
		t.Errorf("the exploration stopped at Limit %d with configurations unexplored: raise Limit, or set AllowTruncated", x.Limit)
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

// IsCheckFailure is an allow func for AssertExhaustive: it accepts the
// problems the owner's own checks raised, an invariant, a step check or a
// refusal by Exploration.OnCommit, for a test that asserts those elsewhere.
func IsCheckFailure[State comparable, Event any](p Problem[State, Event]) bool {
	return errors.Is(p.Err, ErrInvariant) || errors.Is(p.Err, ErrStep) || errors.Is(p.Err, statechart.ErrCommit)
}

// IsUnhandled is an allow func for AssertExhaustive: it accepts the problems
// that are an ErrUnhandled.
func IsUnhandled[State comparable, Event any](p Problem[State, Event]) bool {
	return errors.Is(p.Err, statechart.ErrUnhandled)
}

// item is a configuration with the context it was reached with.
type item[S comparable, C any] struct {
	snap *statechart.Snapshot[S]
	ctx  C
	seed int // whose exploration reached it: an index in From, or -1 for Start's
}

// source is where an outcome came from: the event fired and the
// configuration it was fired in, or Start, or a seed.
type source[S comparable, E any] struct {
	from  *statechart.Snapshot[S] // nil for Start and the seeds
	ev    E
	fired bool // by an event or Start, not a seed restored
	seed  int
}

type explorer[S, K comparable, E statechart.HasKind[K], C statechart.Cloner[C], F any] struct {
	def  *statechart.Definition[S, K, E, C, F]
	x    *Exploration[S, E, C, F]
	opts *statechart.Options[S, E]
	// observer is x.Observer, made safe to share between the workers, or nil.
	observer statechart.Observer[S, E]
	// hook is x.OnCommit, made safe to share between the workers.
	hook statechart.CommitFunc[S, E, C]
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
// view is the machine, kept only for an Invariant or a Step check.
type outcome[S comparable, C, F any] struct {
	snap *statechart.Snapshot[S]
	key  string
	ctx  C
	view statechart.View[S]
	// effects are the step's, kept only for a Step check.
	effects []F
	err     error
	// fallback is the step's Fallback problems' errors, one a pair.
	fallback []error
	// dup is an outcome already seen, which keeps nothing else.
	dup bool
}

// outcomeOf reads what the machine reached. It runs on the workers, which
// share the explorer's state numbering and its seen keys, but only read them:
// the merge, which writes the keys, doesn't run while they do. An outcome
// the merge would only drop, a configuration already seen with nothing else
// to check, keeps nothing, so a level holds less.
func (x *explorer[S, K, E, C, F]) outcomeOf(m *statechart.Machine[S, K, E, C, F], effects []F) outcome[S, C, F] {
	n := x.normalise(m.Snapshot())
	o := outcome[S, C, F]{snap: n, key: x.key(n)}
	if x.x.Key == nil && x.x.Invariant == nil && x.x.Step == nil && x.seen[o.key] {
		o.dup = true
		return o
	}
	o.ctx = m.Context().Clone()
	if x.x.Invariant != nil || x.x.Step != nil {
		o.view = m
	}
	if x.x.Step != nil {
		o.effects = effects
	}
	return o
}

// explored is one configuration's exploration: which Reach states it has
// active, and each event's outcome, in order.
type explored[S comparable, E, C, F any] struct {
	events   []E
	reached  []bool
	outcomes []outcome[S, C, F]
}

// level explores a level of the search, a batch of configurations at a
// time: each batch's events fired on the workers, then its outcomes merged in
// order, which is all that touches the explorer's state. With one worker a
// batch is one configuration, as it always was; with more, batches bound how
// many outcomes wait to be merged.
func (x *explorer[S, K, E, C, F]) level(items []item[S, C]) {
	size := 1
	if x.workers > 1 {
		size = 32 * x.workers
	}
	for len(items) > 0 {
		batch := items[:min(size, len(items))]
		items = items[len(batch):]
		work := make([]explored[S, E, C, F], len(batch))
		for i, it := range batch {
			work[i].events = x.x.Events
			if x.x.EventsFor != nil {
				work[i].events = append(slices.Clip(x.x.Events), x.x.EventsFor(it.ctx.Clone())...)
			}
		}
		x.parallel(len(batch), func(i int) { x.explore(batch[i], &work[i]) })
		for i, it := range batch {
			x.merge(it, &work[i])
			x.report.Events += len(work[i].events)
		}
		x.report.Configurations += len(batch)
	}
}

// parallel calls fn for each of 0..n-1, on up to x.workers goroutines. A
// panic or runtime.Goexit (t.FailNow, say) in fn is passed on to the caller,
// for the lowest i it happened at, as if fn had run on the caller's goroutine:
// a test still fails cleanly, and recover still works.
func (x *explorer[S, K, E, C, F]) parallel(n int, fn func(i int)) {
	workers := min(x.workers, n)
	if workers <= 1 {
		for i := range n {
			fn(i)
		}
		return
	}
	p := &pool{n: n, fn: fn}
	var wg sync.WaitGroup
	for range workers {
		wg.Go(p.work)
	}
	wg.Wait()
	switch {
	case p.first == nil:
	case p.first.goexit:
		runtime.Goexit()
	default:
		panic(p.first.value)
	}
}

// pool is one parallel call's workers' shared state: the next index to
// claim, and the first failure.
type pool struct {
	n      int
	fn     func(i int)
	next   atomic.Int64
	failed atomic.Bool
	mu     sync.Mutex
	first  *workerFailure
}

// work claims indices in order and runs them, until they run out or one
// fails. It checks for a failure before claiming an index, never between
// claiming and running it: as indices are claimed in order, every one below
// a failure has been claimed, and runs, so the lowest failure is found.
func (p *pool) work() {
	for !p.failed.Load() {
		i := int(p.next.Add(1) - 1)
		if i >= p.n {
			return
		}
		if claimed != nil {
			claimed(i)
		}
		if !p.call(i) {
			return
		}
	}
}

// call runs fn(i), recording a panic or a Goexit as a failure, and the
// lowest one as the first.
func (p *pool) call(i int) (ok bool) {
	defer func() {
		if ok {
			return
		}
		// recover is nil for a Goexit, which goes on ending this goroutine
		// once the deferred calls are done.
		f := &workerFailure{i: i, value: recover()}
		f.goexit = f.value == nil
		p.failed.Store(true)
		p.mu.Lock()
		if p.first == nil || i < p.first.i {
			p.first = f
		}
		p.mu.Unlock()
	}()
	p.fn(i)
	return true
}

// claimed, when a test sets it, is called by a worker between claiming an
// index and running it: the window a failure elsewhere must not cut short.
var claimed func(i int)

// workerFailure is a panic or a Goexit on a worker, to pass on.
type workerFailure struct {
	i      int
	value  any
	goexit bool
}

// explore fires each event in a machine restored to it. It runs on a worker,
// so it touches nothing of the explorer's but what it was given.
func (x *explorer[S, K, E, C, F]) explore(it item[S, C], w *explored[S, E, C, F]) {
	if len(x.x.Reach) > 0 {
		if m, err := x.def.Restore(it.ctx.Clone(), it.snap, x.opts); err == nil {
			w.reached = make([]bool, len(x.x.Reach))
			for j, s := range x.x.Reach {
				w.reached[j] = m.Is(s)
			}
		}
	}
	w.outcomes = make([]outcome[S, C, F], len(w.events))
	fb := x.fallbacks()
	for j, ev := range w.events {
		fb.found = nil // a Fire's own pairs
		m, err := x.def.Restore(it.ctx.Clone(), it.snap, fb.opts)
		var res *statechart.Result[E, F]
		if err == nil {
			m.OnCommit(x.hook)
			res, err = m.Fire(context.Background(), ev)
		}
		if err != nil {
			w.outcomes[j].err = err
			// A later microstep failing doesn't undo the fallback an earlier
			// one took, and an Allow that accepts the failure, such as
			// IsUnhandled, mustn't hide it.
			if len(fb.found) > 0 {
				w.outcomes[j].snap = x.normalise(m.Snapshot())
				w.outcomes[j].fallback = fb.found
			}
			continue
		}
		w.outcomes[j] = x.outcomeOf(m, res.Effects)
		w.outcomes[j].fallback = fb.found
	}
}

// merge records a configuration's exploration, as one goroutine would have
// as it went.
func (x *explorer[S, K, E, C, F]) merge(it item[S, C], w *explored[S, E, C, F]) {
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
		src := source[S, E]{from: it.snap, ev: ev, fired: true, seed: it.seed}
		// The fallback came first, in a microstep before any that failed.
		x.reportFallback(o, src)
		switch {
		case o.err != nil:
			x.report.Problems = append(x.report.Problems, Problem[S, E]{Kind: Fired, Snapshot: it.snap, Event: ev, Err: o.err, Seed: it.seed})
		case !o.dup:
			x.enqueue(o, src)
		}
	}
}

// reportFallback reports the outcome's Fallback problems, one a pair. A
// step that reached a configuration already seen counts, as the problem is
// in the step, not where it lands.
func (x *explorer[S, K, E, C, F]) reportFallback(o outcome[S, C, F], src source[S, E]) {
	at := src.from
	if at == nil {
		at = o.snap
	}
	for _, err := range o.fallback {
		x.report.Problems = append(x.report.Problems, Problem[S, E]{
			Kind: Fallback, Snapshot: at, Event: src.ev, Reached: o.snap, Err: err, Seed: src.seed,
		})
	}
}

// fallbacks makes the options a worker fires with: the owner's Observer, if
// any, and a fallbackCheck of the worker's own when the definition has kinds
// that could take a fallback. Watching makes every microstep build its move,
// which costs a machine without such kinds a third of its exploration for
// nothing.
func (x *explorer[S, K, E, C, F]) fallbacks() *fallbackCheck[S, E] {
	fb := &fallbackCheck[S, E]{inside: x.def.Inside, kind: func(ev E) any { return ev.Kind() }, opts: x.opts}
	if len(x.def.Fallbacks()) > 0 {
		fb.opts = &statechart.Options[S, E]{Observer: statechart.Observers(x.observer, fb)}
	}
	return fb
}

// fallbackCheck watches one machine at a time for microsteps that took a
// transition from a proper ancestor of another's source. It keeps every
// distinct pair, each its own problem, so an Allow that accepts one pair
// can't hide another in the same Fire.
type fallbackCheck[S comparable, E any] struct {
	inside func(s, anc S) bool
	kind   func(ev E) any
	opts   *statechart.Options[S, E]
	found  []error
}

func (f *fallbackCheck[S, E]) Microstep(m *statechart.Microstep[S, E]) {
	for _, outer := range m.Taken {
		for _, inner := range m.Taken {
			if !f.inside(inner.From, outer.From) {
				continue
			}
			// Names needn't be unique, so the message, which
			// AssertExhaustive folds by, says all that tells two pairs
			// apart.
			err := fmt.Errorf("%w: on %v, %s ran beside %s inside it",
				ErrFallback, f.kind(m.Event), route(outer), route(inner))
			if !slices.ContainsFunc(f.found, func(e error) bool { return e.Error() == err.Error() }) {
				f.found = append(f.found, err)
			}
		}
	}
}

func (*fallbackCheck[S, E]) Dropped(*statechart.Drop[S, E]) {}

// route names a transition taken, with where it went from and to.
func route[S comparable](t statechart.Taken[S]) string {
	var zero S
	if t.To == zero {
		return fmt.Sprintf("%s (from %v, internal)", t.Name, t.From)
	}
	return fmt.Sprintf("%s (from %v to %v)", t.Name, t.From, t.To)
}

// enqueue checks the invariant on an outcome, and the step that reached it
// if it was fired, then queues its configuration, unless its key was seen.
func (x *explorer[S, K, E, C, F]) enqueue(o outcome[S, C, F], src source[S, E]) {
	n, k := o.snap, o.key
	// A problem at Start or a seed is placed at the configuration reached.
	at := src.from
	if at == nil {
		at = n
	}
	if x.x.Key != nil {
		// The structured part of the key is self-delimiting, so appending the
		// context's key cannot collide with another configuration's.
		k += x.x.Key(o.ctx)
	}
	if x.x.Invariant != nil && !x.broken[k] {
		if err := x.x.Invariant(o.view, o.ctx); err != nil {
			x.broken[k] = true
			x.report.Problems = append(x.report.Problems, Problem[S, E]{
				Kind: Invariant, Snapshot: at, Event: src.ev, Reached: n, Err: fmt.Errorf("%w: %w", ErrInvariant, err), Seed: src.seed,
			})
		}
	}
	if x.x.Step != nil && src.fired {
		step := &Step[S, E, C, F]{Start: src.from == nil, From: src.from, Event: src.ev, Effects: o.effects, To: o.view, Ctx: o.ctx.Clone()}
		if step.Start {
			step.From = &statechart.Snapshot[S]{History: map[S][]S{}} // as Commit.From is
		}
		if err := x.x.Step(step); err != nil {
			x.report.Problems = append(x.report.Problems, Problem[S, E]{
				Kind: StepFailed, Snapshot: at, Event: src.ev, Reached: n, Err: fmt.Errorf("%w: %w", ErrStep, err), Seed: src.seed,
			})
		}
	}
	if !x.seen[k] {
		x.seen[k] = true
		x.queue = append(x.queue, item[S, C]{snap: n, ctx: o.ctx, seed: src.seed})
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
	obs statechart.Observer[S, E]
}

func (l *lockedObserver[S, E]) Microstep(m *statechart.Microstep[S, E]) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.obs.Microstep(m)
}

func (l *lockedObserver[S, E]) Dropped(d *statechart.Drop[S, E]) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.obs.Dropped(d)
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

// rank is s's number. Restore checks every snapshot the explorer gives it, so
// a state it doesn't know is a bug in the explorer.
func (x *explorer[S, K, E, C, F]) rank(s S) uint64 {
	r, ok := x.index[s]
	if !ok {
		panic(fmt.Sprintf("charttest: state %v isn't in the definition", s))
	}
	return r
}

// sortIDs copies ids in text order, so the order of a report does not depend
// on the order the states were declared in.
func (x *explorer[S, K, E, C, F]) sortIDs(ids []S) []S {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b S) int { return cmp.Compare(x.rank(a), x.rank(b)) })
	return out
}

// normalise copies a snapshot with its leaves and history in a canonical
// order, so equal configurations compare equal.
func (x *explorer[S, K, E, C, F]) normalise(s *statechart.Snapshot[S]) *statechart.Snapshot[S] {
	n := &statechart.Snapshot[S]{Leaves: x.sortIDs(s.Leaves)}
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
func (x *explorer[S, K, E, C, F]) key(n *statechart.Snapshot[S]) string {
	b := x.appendIDs(nil, n.Leaves)
	parents := make([]uint64, 0, len(n.History))
	byIndex := make(map[uint64]S, len(n.History))
	for p := range n.History {
		i := x.rank(p)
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
		b = binary.AppendUvarint(b, x.rank(s))
	}
	return b
}
