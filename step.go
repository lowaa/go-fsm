package statechart

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// step is one planned microstep: what it exits and enters, the transitions
// whose actions run, and the configuration and records it leads to.
type step[S, K comparable, E HasKind[K], C Cloner[C], F any] struct {
	m       *Machine[S, K, E, C, F]
	ev      E
	trans   []*planned[S, K, E, C, F]
	exits   []int // in exit order: reverse document order
	entries []int // in entry order: document order
	next    []bool
	records map[int][]int
	start   bool // Start's initial microstep
}

type planned[S, K comparable, E HasKind[K], C, F any] struct {
	t      *transition[S, K, E, C, F]
	target int // the final target after choices; -1 for internal
	domain int // -1 is the implicit top
	exits  []int
	// branches are the choice branches taken on the way to target, in order.
	branches []*branch[S, E, C, F]
}

func (m *Machine[S, K, E, C, F]) microstep(ctx context.Context, ev E, res *Result[E, F]) error {
	view := m.view(m.active) // the guards', choosing and planning alike
	sel, err := m.selectTransitions(ev, view)
	if err != nil {
		return err
	}
	if len(sel) == 0 {
		if m.obs != nil {
			m.obs.Dropped(&Drop[S, E]{Event: ev, Unhandled: true, In: m.Snapshot()})
		}
		return fmt.Errorf("%w: event kind %v in %v", ErrUnhandled, ev.Kind(), m.Configuration())
	}
	st, err := m.plan(ev, sel, view)
	if err != nil {
		return err
	}
	if st == nil { // only ignores
		if m.obs != nil {
			m.obs.Dropped(&Drop[S, E]{Event: ev, In: m.Snapshot()})
		}
		return nil
	}
	return st.execute(ctx, res)
}

// selectTransitions finds each active leaf's candidate, in document order,
// counting a transition reached from several leaves once.
func (m *Machine[S, K, E, C, F]) selectTransitions(ev E, view View[S]) ([]int, error) {
	seen := map[int]bool{}
	var leaves, out []int
	for i, on := range m.active {
		if on && m.def.states[i].typ == Leaf {
			leaves = append(leaves, i)
		}
	}
	// In leaf order, as SCXML orders by atomic state: a transition reached
	// from several leaves takes the place of the first. Index order is
	// document order.
	for _, i := range leaves {
		ti, err := m.candidate(i, ev, view)
		if err != nil {
			return nil, err
		}
		if ti >= 0 && !seen[ti] {
			seen[ti] = true
			out = append(out, ti)
		}
	}
	return out, nil
}

// candidate walks up from leaf to the first state whose transitions for the
// event's kind let one through.
func (m *Machine[S, K, E, C, F]) candidate(leaf int, ev E, view View[S]) (int, error) {
	for s := leaf; s >= 0; s = m.def.states[s].parent {
		idx := m.def.byKey[stateKind[K]{state: s, kind: ev.Kind()}]
		if len(idx) == 0 {
			continue
		}
		ti, err := m.pick(s, idx, ev, view)
		if err != nil || ti >= 0 {
			return ti, err
		}
	}
	return -1, nil
}

// pick chooses among one state's transitions for a kind: the one whose guard
// passes, or the Else. Guards must be exclusive, so two passing is an error.
func (m *Machine[S, K, E, C, F]) pick(s int, idx []int, ev E, view View[S]) (int, error) {
	chosen, elseT := -1, -1
	var also []int // more transitions whose guards passed: only for the error
	for _, i := range idx {
		t := m.def.trans[i].spec
		switch {
		case t.Else:
			elseT = i
		case !t.When.set() || t.When.Fn(m.ctx, ev, view):
			if chosen >= 0 {
				also = append(also, i)
			} else {
				chosen = i
			}
		}
	}
	switch {
	case len(also) > 0:
		// By row, as two unnamed transitions can have the same name.
		rows := []string{m.def.trans[chosen].owner}
		for _, i := range also {
			rows = append(rows, m.def.trans[i].owner)
		}
		return -1, fmt.Errorf("%w: %d guards on %v for %v: %s", ErrAmbiguous, len(rows), m.def.states[s].id, ev.Kind(), strings.Join(rows, ", "))
	case chosen >= 0:
		return chosen, nil
	}
	return elseT, nil
}

// plan works out the microstep for the chosen transitions: their targets
// through choices, their domains and exit sets, conflicts, the history the
// exits record, and what's entered. It returns nil when only ignores were
// chosen.
func (m *Machine[S, K, E, C, F]) plan(ev E, sel []int, view View[S]) (*step[S, K, E, C, F], error) {
	var all []*planned[S, K, E, C, F]
	for _, ti := range sel {
		if t := m.def.trans[ti]; t.spec.Type != Ignore {
			all = append(all, m.planOne(t, ev, view))
		}
	}
	kept, err := m.resolveConflicts(all)
	if err != nil || len(kept) == 0 {
		return nil, err
	}
	return m.build(ev, kept), nil
}

func (m *Machine[S, K, E, C, F]) planOne(t *transition[S, K, E, C, F], ev E, view View[S]) *planned[S, K, E, C, F] {
	p := &planned[S, K, E, C, F]{t: t, target: -1, domain: -1}
	if t.spec.Type == Internal {
		return p
	}
	target := t.to
	if target < 0 { // a reenter without To lands on its source
		target = t.from
	}
	p.target, p.branches = m.resolve(target, ev, view)
	p.domain = m.domain(t, p.target)
	for i, on := range m.active {
		if on && (p.domain < 0 || m.def.inside(i, p.domain)) {
			p.exits = append(p.exits, i)
		}
	}
	return p
}

// resolve follows choices, trying each one's branches in order, and returns
// where it lands and the branches it took.
func (m *Machine[S, K, E, C, F]) resolve(target int, ev E, view View[S]) (int, []*branch[S, E, C, F]) {
	var path []*branch[S, E, C, F]
	for m.def.states[target].typ == Choice {
		brs := m.def.states[target].branches
		for i := range brs {
			if br := &brs[i]; !br.when.set() || br.when.Fn(m.ctx, ev, view) {
				target = br.to
				path = append(path, br)
				break
			}
		}
	}
	return target, path
}

// domain is the transition's domain, as in SCXML: the source itself for a
// local transition, else the innermost composite properly containing both
// source and target. -1 is the implicit top.
func (m *Machine[S, K, E, C, F]) domain(t *transition[S, K, E, C, F], target int) int {
	d := m.def
	if t.spec.Type != Reenter && d.states[t.from].typ == Composite && d.inside(target, t.from) {
		return t.from
	}
	a := d.lca(t.from, target)
	if a == t.from || a == target {
		a = d.states[a].parent
	}
	// a is a composite, or -1: Define rejects a route whose lca is a
	// parallel state other than the source or target, and a parallel
	// state's parent is never parallel, as regions are composites.
	return a
}

// resolveConflicts settles transitions whose exit sets overlap, in two
// passes so the result doesn't depend on the order they're in. First, a
// transition loses to an overlapping one whose source is inside its own:
// the inner state wins. Then any two survivors that still overlap are
// unrelated, which is a modelling mistake.
func (m *Machine[S, K, E, C, F]) resolveConflicts(all []*planned[S, K, E, C, F]) ([]*planned[S, K, E, C, F], error) {
	var kept []*planned[S, K, E, C, F]
	for _, p := range all {
		if !m.beaten(p, all) {
			kept = append(kept, p)
		}
	}
	for i, p := range kept {
		for _, q := range kept[i+1:] {
			if overlap(p.exits, q.exits) {
				return nil, fmt.Errorf("%w: %s and %s exit the same states", ErrConflict, p.t.name, q.t.name)
			}
		}
	}
	return kept, nil
}

func (m *Machine[S, K, E, C, F]) beaten(p *planned[S, K, E, C, F], all []*planned[S, K, E, C, F]) bool {
	for _, q := range all {
		if q != p && overlap(p.exits, q.exits) && m.def.inside(q.t.from, p.t.from) {
			return true
		}
	}
	return false
}

func overlap(a, b []int) bool {
	for _, x := range a {
		if slices.Contains(b, x) {
			return true
		}
	}
	return false
}

// build records the history the exits write, then works out what's entered,
// resolving history against the records just written, as SCXML does.
func (m *Machine[S, K, E, C, F]) build(ev E, kept []*planned[S, K, E, C, F]) *step[S, K, E, C, F] {
	exitSet := make([]bool, len(m.def.states))
	var exits []int
	for _, p := range kept {
		for _, s := range p.exits {
			if !exitSet[s] {
				exitSet[s] = true
				exits = append(exits, s)
			}
		}
	}
	records := m.record(exits)
	entry := newEntry(m.def, records)
	for _, p := range kept {
		if p.target >= 0 {
			entry.descend(p.target)
			entry.ascend(p.target, p.domain)
		}
	}
	base := make([]bool, len(m.active))
	for i, on := range m.active {
		base[i] = on && !exitSet[i]
	}
	ordered := m.def.byOrder(exits)
	for i, j := 0, len(ordered)-1; i < j; i, j = i+1, j-1 {
		ordered[i], ordered[j] = ordered[j], ordered[i]
	}
	return &step[S, K, E, C, F]{
		m: m, ev: ev, trans: kept, exits: ordered,
		entries: entry.order(), next: entry.active(base), records: records,
	}
}

// record returns the history records after exiting exits: every composite
// with a history state records what it had active. A deep record is the
// active leaves below it; a shallow-only one, its active child.
func (m *Machine[S, K, E, C, F]) record(exits []int) map[int][]int {
	records := m.records // copied on the first write: most steps exit no history
	copied := false
	for _, c := range exits {
		n := m.def.states[c]
		if n.deepH < 0 && n.shallowH < 0 {
			continue
		}
		if !copied {
			records, copied = maps.Clone(m.records), true
		}
		records[c] = m.recordOf(c)
	}
	return records
}

// recordOf is what composite c records as it's exited: its active leaves
// for a deep history, its active child for a shallow one alone, in document
// order, as the scan is.
func (m *Machine[S, K, E, C, F]) recordOf(c int) []int {
	deep := m.def.states[c].deepH >= 0
	var rec []int
	for i, on := range m.active {
		if !on || !m.def.inside(i, c) {
			continue
		}
		if (deep && m.def.states[i].typ == Leaf) || (!deep && m.def.states[i].parent == c) {
			rec = append(rec, i)
		}
	}
	return rec
}

// execute runs the step's actions on a copy of the context, commits, and only
// then lets the move take effect.
func (st *step[S, K, E, C, F]) execute(ctx context.Context, res *Result[E, F]) error {
	m := st.m
	work := m.ctx.Clone()
	out := &outbox[S, K, E, C, F]{config: m.view(m.active), def: m.def, exits: st.exits}
	for _, s := range st.exits {
		out.state, out.trans = s, nil
		out.run(ctx, m.def.states[s].exit, work, st.ev)
	}
	for i, p := range st.trans {
		out.trans, out.taken = p.t, i
		out.effects = append(out.effects, p.t.spec.Emit...)
		out.run(ctx, p.t.spec.Do, work, st.ev)
		for _, br := range p.branches {
			out.effects = append(out.effects, br.spec.Emit...)
			out.run(ctx, br.spec.Do, work, st.ev)
		}
	}
	out.config = m.view(st.next)
	for _, s := range st.entries {
		out.state, out.trans = s, nil
		out.run(ctx, m.def.states[s].entry, work, st.ev)
	}
	var move *Microstep[S, E]
	if m.commit != nil || m.obs != nil {
		move = &Microstep[S, E]{
			Event: st.ev, Start: st.start, From: m.snapshot(m.active, m.records), To: m.snapshot(st.next, st.records),
			Taken: st.taken(), Notes: out.notes,
		}
	}
	if m.commit != nil {
		c := &Commit[S, E, C]{Microstep: *move, Before: m.ctx, After: work}
		if m.obs != nil {
			c.Microstep = *move.clone() // the hook's own, which it may change
		}
		if err := m.commit(ctx, c); err != nil {
			return fmt.Errorf("%w: %w", ErrCommit, err)
		}
	}
	m.active, m.records, m.ctx = st.next, st.records, work
	res.Effects = append(res.Effects, out.effects...)
	m.queue = append(m.queue, out.raised...)
	if m.obs != nil {
		m.obs.Microstep(move)
	}
	return nil
}

func (st *step[S, K, E, C, F]) taken() []Taken[S] {
	d := st.m.def
	id := func(i int) S {
		var zero S
		if i < 0 {
			return zero
		}
		return d.states[i].id
	}
	out := make([]Taken[S], len(st.trans))
	for i, p := range st.trans {
		tk := Taken[S]{Name: p.t.name, Region: id(p.t.region), From: id(p.t.from), To: id(p.target)}
		for _, br := range p.branches {
			tk.Branches = append(tk.Branches, br.name)
		}
		out[i] = tk
	}
	return out
}

// outbox is the Out an action gets: a view of the configuration, and where
// its raised events, effects and notes collect until the commit.
type outbox[S, K comparable, E HasKind[K], C Cloner[C], F any] struct {
	*config[S, K, E, C, F]
	def     *Definition[S, K, E, C, F]
	exits   []int
	effects []F
	raised  []E
	notes   []Note[S]
	// state is the state whose entry or exit actions are running, when trans
	// is nil; trans is the transition whose actions, or whose branches', are,
	// and taken its index in the step. They say where a note came from.
	state int
	trans *transition[S, K, E, C, F]
	taken int
}

func (o *outbox[S, K, E, C, F]) Raise(ev E) { o.raised = append(o.raised, ev) }
func (o *outbox[S, K, E, C, F]) Emit(f F)   { o.effects = append(o.effects, f) }
func (o *outbox[S, K, E, C, F]) Note(s string) {
	n := Note[S]{Text: s, Taken: -1}
	var region int
	if o.trans != nil {
		n.Transition, n.Taken, region = o.trans.name, o.taken, o.trans.region
	} else {
		region = o.def.regionOf(o.state)
	}
	if region >= 0 {
		n.Region = o.def.states[region].id
	}
	o.notes = append(o.notes, n)
}

func (o *outbox[S, K, E, C, F]) Exited(s S) bool {
	i, ok := o.def.index[s]
	return ok && slices.Contains(o.exits, i)
}

func (o *outbox[S, K, E, C, F]) run(ctx context.Context, actions []Action[S, E, C, F], c C, ev E) {
	for _, a := range actions {
		a.Fn(ctx, c, ev, o)
	}
}
