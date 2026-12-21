package statechart

// reach finds the states that can become active: from the initial entry,
// then through every transition of a state that can, its targets entered as
// they would be. Unused states, with everything inside them, can seed it too.
type reach[S, K comparable, E HasKind[K], C Cloner[C], F any] struct {
	def    *Definition[S, K, E, C, F]
	marked []bool
	// descended is marked and default-entered too. A state marked only as
	// an ancestor on the way to a target hasn't had its default entry
	// followed, and a later default entry of it must still follow it.
	descended []bool
	work      []int
	from      map[int][]int // a state's transitions, by source
}

func newReach[S, K comparable, E HasKind[K], C Cloner[C], F any](def *Definition[S, K, E, C, F]) *reach[S, K, E, C, F] {
	r := &reach[S, K, E, C, F]{def: def, marked: make([]bool, len(def.states)), descended: make([]bool, len(def.states)), from: map[int][]int{}}
	for i, t := range def.trans {
		r.from[t.from] = append(r.from[t.from], i)
	}
	return r
}

// enter marks s as entered by default, and the states an entry of s also
// enters: the way up to the root, and every region of a parallel state on it.
func (r *reach[S, K, E, C, F]) enter(s int) {
	r.down(s)
	for p := r.def.states[s].parent; p >= 0; p = r.def.states[p].parent {
		r.markOnly(p)
		if r.def.states[p].typ == Parallel {
			for _, c := range r.def.states[p].children {
				r.down(c)
			}
		}
	}
}

func (r *reach[S, K, E, C, F]) markOnly(s int) {
	if !r.marked[s] {
		r.marked[s] = true
		r.work = append(r.work, s)
	}
}

// down marks s and what entering it by default enters. A history state can
// also restore anything once active below its parent, which is reachable
// already, so only its default entry is new.
func (r *reach[S, K, E, C, F]) down(s int) {
	if r.descended[s] {
		return
	}
	r.descended[s] = true
	r.markOnly(s)
	n := r.def.states[s]
	switch n.typ {
	case Composite:
		if n.initial >= 0 {
			r.down(n.initial)
		}
	case Parallel:
		for _, c := range n.children {
			r.down(c)
		}
	case Choice:
		for _, br := range n.branches {
			if br.to >= 0 {
				r.enter(br.to)
			}
		}
	case DeepHistory, ShallowHistory:
		r.historyDefault(n)
	case Leaf:
	}
}

func (r *reach[S, K, E, C, F]) historyDefault(n *node[S, E, C, F]) {
	if n.deflt >= 0 {
		r.enter(n.deflt)
		return
	}
	if p := r.def.states[n.parent]; p.initial >= 0 {
		r.down(p.initial)
	}
}

// all marks s and everything inside it: an unused state covers its
// descendants.
func (r *reach[S, K, E, C, F]) all(s int) {
	r.markOnly(s)
	for _, c := range r.def.states[s].children {
		r.all(c)
	}
}

// run drains the work list, entering the targets of the transitions of every
// state marked.
func (r *reach[S, K, E, C, F]) run() {
	for len(r.work) > 0 {
		s := r.work[len(r.work)-1]
		r.work = r.work[:len(r.work)-1]
		if r.def.states[s].typ.pseudo() {
			continue
		}
		for _, ti := range r.from[s] {
			if t := r.def.trans[ti]; t.to >= 0 {
				r.enter(t.to)
			}
		}
	}
}

func (b *builder[S, K, E, C, F]) checkReachability() {
	plain := newReach(b.def)
	plain.enter(b.def.root)
	plain.run()
	for _, i := range b.declared { // problems in declaration order
		if n := b.def.states[i]; n.unused && plain.marked[i] {
			b.fail("state %v is marked Unused but is reachable; remove the marker", n.id)
		}
	}
	seeded := newReach(b.def)
	seeded.enter(b.def.root)
	for i, n := range b.def.states {
		if n.unused {
			seeded.all(i)
		}
	}
	seeded.run()
	for _, i := range b.declared {
		if n := b.def.states[i]; !seeded.marked[i] {
			b.fail("state %v can't be reached from the initial configuration; mark it Unused while it's being written", n.id)
		}
	}
}
