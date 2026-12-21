package statechart

import (
	"context"
	"fmt"
)

// Machine is one instance of a Definition. It isn't safe for concurrent use:
// its owner is the only goroutine that calls it.
type Machine[State, Kind comparable, Event HasKind[Kind], Ctx Cloner[Ctx], Effect any] struct {
	def     *Definition[State, Kind, Event, Ctx, Effect]
	ctx     Ctx
	active  []bool
	records map[int][]int // composite -> recorded states: deep leaves, or a shallow child
	started bool
	inFire  bool
	commit  CommitFunc[State, Event, Ctx]
	obs     Observer[State, Event]
	max     int
	queue   []Event
}

// New makes a machine that hasn't entered anything yet, so the hooks can be
// attached before the first commit. Call Start next.
func (d *Definition[S, K, E, C, F]) New(c C, opts *Options[S, E]) *Machine[S, K, E, C, F] {
	m := &Machine[S, K, E, C, F]{
		def: d, ctx: c, active: make([]bool, len(d.states)),
		records: map[int][]int{}, max: defaultMaxChain,
	}
	if opts != nil {
		m.obs = opts.Observer
		if opts.MaxChain > 0 {
			m.max = opts.MaxChain
		}
	}
	return m
}

// OnCommit sets the hook that saves each microstep before it takes effect.
func (m *Machine[S, K, E, C, F]) OnCommit(f CommitFunc[S, E, C]) { m.commit = f }

// Start enters the initial configuration as a microstep of its own, with ev
// as the event its entry actions see. ev is never matched against
// transitions, nor asked its kind, so it may be the zero Event, a nil
// interface included; the entry actions still get it, and must expect it.
// If the initial commit fails, nothing has started, and Start may be called
// again.
func (m *Machine[S, K, E, C, F]) Start(ctx context.Context, ev E) (*Result[E, F], error) {
	res := &Result[E, F]{}
	switch {
	case m.inFire:
		return res, ErrReentrant
	case m.started:
		return res, ErrStarted
	}
	m.inFire = true
	defer m.leave()
	entry := newEntry(m.def, nil)
	entry.descend(m.def.root)
	st := &step[S, K, E, C, F]{m: m, ev: ev, next: entry.active(make([]bool, len(m.def.states))), records: m.records, entries: entry.order(), start: true}
	if err := st.execute(ctx, res); err != nil {
		return res, err
	}
	m.started = true
	// Everything queued now was raised, so all of it counts towards the
	// limit, as Fire's raised events do.
	return res, m.drain(ctx, res, 1)
}

// Fire handles ev and every event its actions raise, to completion. The
// result is never nil: it holds the effects of the microsteps that committed,
// even alongside an error, and the events left unhandled.
func (m *Machine[S, K, E, C, F]) Fire(ctx context.Context, ev E) (*Result[E, F], error) {
	res := &Result[E, F]{}
	switch {
	case m.inFire:
		res.Unprocessed = []E{ev}
		return res, ErrReentrant
	case !m.started:
		res.Unprocessed = []E{ev}
		return res, ErrNotStarted
	}
	m.inFire = true
	defer m.leave()
	m.queue = append(m.queue, ev)
	return res, m.drain(ctx, res, 0)
}

// leave runs on every way out of Start or Fire, a panic included, so a
// recovered machine is still usable: the queue is always empty afterwards.
func (m *Machine[S, K, E, C, F]) leave() {
	m.inFire = false
	m.queue = nil
}

// drain handles the queue, each event a microstep, until it's empty or one
// fails. n counts the raised events handled so far, starting at 0 when the
// first event in the queue is the one fired, which doesn't count.
func (m *Machine[S, K, E, C, F]) drain(ctx context.Context, res *Result[E, F], n int) error {
	for ; len(m.queue) > 0; n++ {
		ev := m.queue[0]
		if n > m.max {
			res.Unprocessed = append(res.Unprocessed, m.queue...)
			return fmt.Errorf("%w: more than %d raised events", ErrLivelock, m.max)
		}
		m.queue = m.queue[1:]
		if err := m.microstep(ctx, ev, res); err != nil {
			res.Unprocessed = append(append(res.Unprocessed, ev), m.queue...)
			return err
		}
	}
	return nil
}

// Is reports whether s, or any state inside it, is active.
func (m *Machine[S, K, E, C, F]) Is(s S) bool { return m.def.is(m.active, s) }

// Configuration is the active leaves, in document order.
func (m *Machine[S, K, E, C, F]) Configuration() []S { return m.def.leaves(m.active) }

// Context is the current context. Each commit replaces it, so call it each
// time rather than keeping the pointer. It panics during Fire: inside the
// machine, the context is the one handed to the action or the hook.
func (m *Machine[S, K, E, C, F]) Context() C {
	if m.inFire {
		panic("statechart: Context called during Fire or Start; use the context the action or hook was given")
	}
	return m.ctx
}

// Can reports whether ev would be handled, guards included, without handling
// it. Called during Fire, it answers for the configuration from before the
// microstep running, like the machine's other methods.
func (m *Machine[S, K, E, C, F]) Can(ev E) bool {
	if !m.started {
		return false
	}
	view := m.view(m.active)
	sel, err := m.selectTransitions(ev, view)
	if err != nil || len(sel) == 0 {
		return false
	}
	_, err = m.plan(ev, sel, view)
	return err == nil
}

// Snapshot is the configuration and history records, for Restore.
func (m *Machine[S, K, E, C, F]) Snapshot() *Snapshot[S] { return m.snapshot(m.active, m.records) }

func (m *Machine[S, K, E, C, F]) snapshot(active []bool, records map[int][]int) *Snapshot[S] {
	s := &Snapshot[S]{Leaves: m.def.leaves(active), History: map[S][]S{}}
	for p, rec := range records {
		ids := make([]S, len(rec))
		for i, r := range rec { // kept in document order
			ids[i] = m.def.states[r].id
		}
		s.History[m.def.states[p].id] = ids
	}
	return s
}

func (m *Machine[S, K, E, C, F]) view(active []bool) *config[S, K, E, C, F] {
	return &config[S, K, E, C, F]{def: m.def, active: active}
}

// config is a View over one configuration.
type config[S, K comparable, E HasKind[K], C Cloner[C], F any] struct {
	def    *Definition[S, K, E, C, F]
	active []bool
}

func (c *config[S, K, E, C, F]) Is(s S) bool        { return c.def.is(c.active, s) }
func (c *config[S, K, E, C, F]) Configuration() []S { return c.def.leaves(c.active) }

func (d *Definition[S, K, E, C, F]) is(active []bool, s S) bool {
	i, ok := d.index[s]
	return ok && active[i]
}

// leaves is the active leaves' IDs, in document order, which is index order.
func (d *Definition[S, K, E, C, F]) leaves(active []bool) []S {
	out := []S{} // never nil: a persisted empty snapshot's Leaves is [], not null
	for i, on := range active {
		if on && d.states[i].typ == Leaf {
			out = append(out, d.states[i].id)
		}
	}
	return out
}
