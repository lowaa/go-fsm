package fsm

// entry collects the states a microstep enters, as SCXML's
// addDescendantStatesToEnter and addAncestorStatesToEnter do. History states
// are replaced by their records; pseudo-states are never entered themselves.
type entry[S, K comparable, E HasKind[K], C Cloner[C], F any] struct {
	def     *Definition[S, K, E, C, F]
	records map[int][]int
	set     []bool
	list    []int
}

func newEntry[S, K comparable, E HasKind[K], C Cloner[C], F any](def *Definition[S, K, E, C, F], records map[int][]int) *entry[S, K, E, C, F] {
	return &entry[S, K, E, C, F]{def: def, records: records, set: make([]bool, len(def.states))}
}

func (e *entry[S, K, E, C, F]) add(s int) {
	if !e.set[s] {
		e.set[s] = true
		e.list = append(e.list, s)
	}
}

// any reports whether something inside region (or region itself) is being
// entered already.
func (e *entry[S, K, E, C, F]) any(region int) bool {
	for _, s := range e.list {
		if e.def.within(s, region) {
			return true
		}
	}
	return false
}

// descend enters s and its default descendants: a composite's initial child,
// every region of a parallel state.
func (e *entry[S, K, E, C, F]) descend(s int) {
	n := e.def.states[s]
	if n.typ.history() {
		e.history(n)
		return
	}
	e.add(s)
	switch n.typ {
	case Composite:
		e.descend(n.initial)
	case Parallel:
		e.enterRegions(s)
	case Leaf, Choice, DeepHistory, ShallowHistory:
	}
}

// enterRegions enters, by default, each region of parallel state p that
// nothing is entering yet: a parallel state is all its regions at once.
func (e *entry[S, K, E, C, F]) enterRegions(p int) {
	for _, c := range e.def.states[p].children {
		if !e.any(c) {
			e.descend(c)
		}
	}
}

// ascend enters the states between s and anc, anc excluded (-1 is the
// implicit top), and the other regions of any parallel state among them.
func (e *entry[S, K, E, C, F]) ascend(s, anc int) {
	for a := e.def.states[s].parent; a >= 0 && a != anc; a = e.def.states[a].parent {
		e.add(a)
		if e.def.states[a].typ == Parallel {
			e.enterRegions(a)
		}
	}
}

// history enters what h's parent recorded, or the history's default entry
// when there's no record yet. A deep record is leaves: all of them are
// entered before any ancestor, so a parallel state on the way doesn't fill a
// recorded region with its default. A shallow history over a deep record
// takes the child that holds the recorded leaves.
func (e *entry[S, K, E, C, F]) history(h *node[S, E, C, F]) {
	p := h.parent
	rec, ok := e.records[p]
	if !ok || len(rec) == 0 {
		e.historyDefault(h, p)
		return
	}
	pn := e.def.states[p]
	if h.typ == ShallowHistory && pn.deepH >= 0 {
		e.descend(e.childHolding(p, rec[0]))
		return
	}
	if pn.deepH < 0 { // a shallow-only record is the child itself
		e.descend(rec[0])
		return
	}
	for _, r := range rec {
		e.descend(r)
	}
	for _, r := range rec {
		e.ascend(r, p)
	}
}

func (e *entry[S, K, E, C, F]) historyDefault(h *node[S, E, C, F], p int) {
	if h.deflt >= 0 {
		e.descend(h.deflt)
		e.ascend(h.deflt, p)
		return
	}
	e.descend(e.def.states[p].initial)
}

// childHolding is the child of p that s is in.
func (e *entry[S, K, E, C, F]) childHolding(p, s int) int {
	for e.def.states[s].parent != p {
		s = e.def.states[s].parent
	}
	return s
}

// order is the states entered, in document order.
func (e *entry[S, K, E, C, F]) order() []int { return e.def.byOrder(e.list) }

// active is base with the entered states added.
func (e *entry[S, K, E, C, F]) active(base []bool) []bool {
	out := append([]bool(nil), base...)
	for _, s := range e.list {
		out[s] = true
	}
	return out
}
