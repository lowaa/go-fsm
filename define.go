package statechart

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
)

// Definition is a validated, compiled Spec. It is immutable and safe to share
// between goroutines; each Machine made from it is not.
type Definition[State, Kind comparable, Event HasKind[Kind], Ctx Cloner[Ctx], Effect any] struct {
	states []*node[State, Event, Ctx, Effect]
	index  map[State]int
	root   int
	trans  []*transition[State, Kind, Event, Ctx, Effect]
	// byKey lists a state's transitions for an event kind, in declaration order.
	byKey map[stateKind[Kind]][]int
	// fallbacks is what Fallbacks returns.
	fallbacks []Kind
}

type stateKind[Kind comparable] struct {
	state int
	kind  Kind
}

// node is a compiled state. Indices into Definition.states stand in for
// pointers, so a configuration is a plain []bool.
type node[State comparable, Event, Ctx, Effect any] struct {
	spec     *StateSpec[State, Event, Ctx, Effect]
	id       State
	typ      StateType
	parent   int // -1 for the root
	children []int
	initial  int // -1 when none
	deflt    int // -1 when none
	branches []branch[State, Event, Ctx, Effect]
	entry    []Action[State, Event, Ctx, Effect]
	exit     []Action[State, Event, Ctx, Effect]
	unused   bool
	depth    int
	order    int // document order: a pre-order walk, children as declared
	deepH    int // the deep history child, -1 when none
	shallowH int // the shallow history child, -1 when none
}

type branch[State comparable, Event, Ctx, Effect any] struct {
	spec *BranchSpec[State, Event, Ctx, Effect]
	when Guard[State, Event, Ctx]
	to   int
	name string
}

type transition[State, Kind comparable, Event HasKind[Kind], Ctx, Effect any] struct {
	spec *TransitionSpec[State, Kind, Event, Ctx, Effect]
	from int
	to   int // -1 when none
	name string
	// owner names it in Define's errors, with its row: names needn't be
	// unique.
	owner string
	// region is the innermost region holding from, from included, or -1.
	region int
}

// Define validates spec and compiles it. Every problem found is reported, in
// one error wrapping ErrInvalidSpec. The definition keeps a copy of spec, so
// changing spec afterwards doesn't change it. The copy is of the spec's
// slices: effects that are pointers or maps still point at what the
// caller's do.
func Define[State, Kind comparable, Event HasKind[Kind], Ctx Cloner[Ctx], Effect any](spec *Spec[State, Kind, Event, Ctx, Effect]) (*Definition[State, Kind, Event, Ctx, Effect], error) {
	b := &builder[State, Kind, Event, Ctx, Effect]{
		spec: spec.clone(),
		def: &Definition[State, Kind, Event, Ctx, Effect]{
			index: map[State]int{},
			byKey: map[stateKind[Kind]][]int{},
			root:  -1,
		},
	}
	b.build()
	if len(b.errs) > 0 {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSpec, errors.Join(b.errs...))
	}
	return b.def, nil
}

// clone copies every slice of the spec the definition keeps a pointer into
// or reads at run time; guards' and actions' funcs are shared, as they're
// values that can't change.
func (s *Spec[S, K, E, C, F]) clone() *Spec[S, K, E, C, F] {
	c := *s
	c.States = slices.Clone(s.States)
	for i := range c.States {
		st := &c.States[i]
		st.Entry, st.Exit = slices.Clone(st.Entry), slices.Clone(st.Exit)
		st.Branches = slices.Clone(st.Branches)
		for j := range st.Branches {
			br := &st.Branches[j]
			br.Do, br.Emit = slices.Clone(br.Do), slices.Clone(br.Emit)
		}
	}
	c.Transitions = slices.Clone(s.Transitions)
	for i := range c.Transitions {
		t := &c.Transitions[i]
		t.Do, t.Emit = slices.Clone(t.Do), slices.Clone(t.Emit)
	}
	return &c
}

// builder holds what compiling and validating share, so each check is a
// short method.
type builder[State, Kind comparable, Event HasKind[Kind], Ctx Cloner[Ctx], Effect any] struct {
	spec *Spec[State, Kind, Event, Ctx, Effect]
	def  *Definition[State, Kind, Event, Ctx, Effect]
	errs []error
	// declared is the states' indices in the order they were declared, for
	// the checks that report problems state by state, once renumber has
	// made indices document order.
	declared []int
}

func (b *builder[S, K, E, C, F]) fail(format string, args ...any) {
	b.errs = append(b.errs, fmt.Errorf(format, args...))
}

func (b *builder[S, K, E, C, F]) build() {
	b.checkCtx()
	b.indexStates()
	if !b.linkParents() {
		return // the tree is broken: later checks would only add noise
	}
	b.orderStates()
	if len(b.errs) > 0 {
		return // a cycle of parents: walking up the tree wouldn't end
	}
	b.renumber()
	b.compileStates()
	b.compileTransitions()
	if len(b.errs) > 0 {
		return
	}
	b.checkRoutes()
	b.checkReachability()
	b.findFallbacks()
}

// findFallbacks lists the kinds that a state, and a state inside a parallel
// state at or below it, both take a transition on, ignores aside: as each
// active leaf's search stops at its first candidate, only those can run a
// transition beside one inside its source, reached from another region.
func (b *builder[S, K, E, C, F]) findFallbacks() {
	var kinds []K
	from := map[K][]int{}
	for _, t := range b.def.trans {
		if t.spec.Type == Ignore {
			continue
		}
		if _, seen := from[t.spec.On]; !seen {
			kinds = append(kinds, t.spec.On)
		}
		from[t.spec.On] = append(from[t.spec.On], t.from)
	}
	for _, k := range kinds {
		if b.def.anyParallelBetween(from[k]) {
			b.def.fallbacks = append(b.def.fallbacks, k)
		}
	}
}

// anyParallelBetween reports whether, of states, one is inside a parallel
// state that is another or inside it.
func (d *Definition[S, K, E, C, F]) anyParallelBetween(states []int) bool {
	for _, anc := range states {
		for _, s := range states {
			if d.parallelBetween(s, anc) {
				return true
			}
		}
	}
	return false
}

// parallelBetween reports whether s is inside a parallel state that is anc
// or inside it.
func (d *Definition[S, K, E, C, F]) parallelBetween(s, anc int) bool {
	if !d.inside(s, anc) {
		return false
	}
	for p := d.states[s].parent; ; p = d.states[p].parent {
		if d.states[p].typ == Parallel {
			return true
		}
		if p == anc {
			return false
		}
	}
}

// Actions change the context in place on a clone; with a value type every
// change would be made to a copy and lost.
func (b *builder[S, K, E, C, F]) checkCtx() {
	t := reflect.TypeFor[C]()
	if t.Kind() != reflect.Pointer {
		b.fail("the context type %v isn't a pointer: actions' changes to it would be lost", t)
	}
}

func (b *builder[S, K, E, C, F]) indexStates() {
	var zero S
	for i := range b.spec.States {
		s := &b.spec.States[i]
		if s.ID == zero {
			b.fail("state %d has the zero value as its ID; start an iota enum at 1", i)
			continue
		}
		if _, dup := b.def.index[s.ID]; dup {
			b.fail("state %v is declared twice", s.ID)
			continue
		}
		b.def.index[s.ID] = len(b.def.states)
		b.def.states = append(b.def.states, &node[S, E, C, F]{
			spec: s, id: s.ID, typ: s.Type, parent: -1, initial: -1, deflt: -1,
			entry: s.Entry, exit: s.Exit, unused: s.Unused, deepH: -1, shallowH: -1,
		})
	}
}

// linkParents sets each state's parent and children, and finds the root.
// It reports false when the tree can't be built.
func (b *builder[S, K, E, C, F]) linkParents() bool {
	var zero S
	ok := true
	for i, n := range b.def.states {
		switch {
		case n.spec.Parent == zero && n.id == b.spec.Root:
			b.def.root = i
		case n.spec.Parent == zero:
			b.fail("state %v has no parent, and isn't the root", n.id)
			ok = false
		default:
			p, found := b.def.index[n.spec.Parent]
			if !found {
				b.fail("state %v has an unknown parent %v", n.id, n.spec.Parent)
				ok = false
				continue
			}
			n.parent = p
			b.def.states[p].children = append(b.def.states[p].children, i)
		}
	}
	if b.def.root < 0 {
		b.fail("the root %v isn't declared, or has a parent", b.spec.Root)
		return false
	}
	return ok
}

// orderStates walks the tree from the root, setting depth and document order.
// A state the walk never reaches is part of a cycle of parents.
func (b *builder[S, K, E, C, F]) orderStates() {
	seen := 0
	var walk func(i, depth int)
	walk = func(i, depth int) {
		n := b.def.states[i]
		n.depth, n.order = depth, seen
		seen++
		for _, c := range n.children {
			walk(c, depth+1)
		}
	}
	for _, n := range b.def.states {
		n.order = -1
	}
	walk(b.def.root, 0)
	for _, n := range b.def.states {
		if n.order < 0 {
			b.fail("state %v is in a cycle of parents", n.id)
		}
	}
}

// renumber makes each state's index its document order, so a list of
// states built by scanning a []bool is already in document order, and one
// built otherwise sorts as ints. Only the tree is linked so far: parents,
// children, the root and the ID index.
func (b *builder[S, K, E, C, F]) renumber() {
	d := b.def
	states := make([]*node[S, E, C, F], len(d.states))
	b.declared = make([]int, len(d.states))
	for old, n := range d.states {
		states[n.order] = n
		b.declared[old] = n.order
	}
	at := func(old int) int { return d.states[old].order }
	for _, n := range d.states {
		if n.parent >= 0 {
			n.parent = at(n.parent)
		}
		for j, c := range n.children {
			n.children[j] = at(c)
		}
	}
	d.root = at(d.root)
	for id, old := range d.index {
		d.index[id] = at(old)
	}
	d.states = states
}

// regionOf is the innermost region holding s, s included: a child of a
// parallel state. It is -1 when s isn't inside a parallel state.
func (d *Definition[S, K, E, C, F]) regionOf(s int) int {
	for ; s >= 0; s = d.states[s].parent {
		if p := d.states[s].parent; p >= 0 && d.states[p].typ == Parallel {
			return s
		}
	}
	return -1
}

// byOrder returns the states in document order, which is index order.
func (d *Definition[S, K, E, C, F]) byOrder(states []int) []int {
	out := slices.Clone(states)
	slices.Sort(out)
	return out
}

func (b *builder[S, K, E, C, F]) lookup(id S, what string, owner any) int {
	i, ok := b.def.index[id]
	if !ok {
		b.fail("%v: %s %v isn't a state", owner, what, id)
		return -1
	}
	return i
}

func (b *builder[S, K, E, C, F]) checkGuard(g Guard[S, E, C], owner any) {
	if !g.set() {
		return
	}
	if g.Name == "" {
		b.fail("%v: a guard has no name", owner)
	}
	if g.Fn == nil {
		b.fail("%v: guard %q has no function", owner, g.Name)
	}
}

func (b *builder[S, K, E, C, F]) checkActions(actions []Action[S, E, C, F], owner any) {
	for _, a := range actions {
		if a.Name == "" {
			b.fail("%v: an action has no name", owner)
		}
		if a.Fn == nil {
			b.fail("%v: action %q has no function", owner, a.Name)
		}
	}
}
