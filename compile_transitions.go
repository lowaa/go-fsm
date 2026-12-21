package statechart

import (
	"fmt"
	"strings"
)

func (b *builder[S, K, E, C, F]) compileTransitions() {
	// Groups are checked in the order they first appear, not map order, so
	// Define's error reads the same on every run.
	var order []stateKind[K]
	for i := range b.spec.Transitions {
		t := &b.spec.Transitions[i]
		tr := b.compileTransition(i, t)
		if tr == nil {
			continue
		}
		key := stateKind[K]{state: tr.from, kind: t.On}
		if _, seen := b.def.byKey[key]; !seen {
			order = append(order, key)
		}
		b.def.byKey[key] = append(b.def.byKey[key], len(b.def.trans))
		b.def.trans = append(b.def.trans, tr)
	}
	for _, key := range order {
		b.checkGroup(key, b.def.byKey[key])
	}
}

func transitionName[S, K comparable, E HasKind[K], C, F any](t *TransitionSpec[S, K, E, C, F]) string {
	var zero S
	switch {
	case t.Name != "":
		return t.Name
	case t.Type == Ignore:
		return fmt.Sprintf("%v --%v--> ignore", t.From, t.On)
	case t.Type == Internal:
		return fmt.Sprintf("%v --%v--> internal", t.From, t.On)
	case t.Type == Reenter && t.To == zero:
		return fmt.Sprintf("%v --%v--> reenter", t.From, t.On)
	}
	return fmt.Sprintf("%v --%v--> %v", t.From, t.On, t.To)
}

func (b *builder[S, K, E, C, F]) compileTransition(i int, t *TransitionSpec[S, K, E, C, F]) *transition[S, K, E, C, F] {
	var zeroK K
	name := transitionName(t)
	owner := fmt.Sprintf("transition %d (%s)", i, name)
	if strings.ContainsAny(t.Name, "\r\n") {
		b.fail("transition %d: its Name has a line break, which would split the diagram and the listing", i)
	}
	from := b.lookup(t.From, "source", owner)
	if t.On == zeroK {
		b.fail("%s: its event kind is the zero value; start an iota enum at 1, so a row that forgets On doesn't match a real kind", owner)
	}
	b.checkGuard(t.When, owner)
	b.checkActions(t.Do, owner)
	if t.Else && t.When.set() {
		b.fail("%s: an Else has no guard of its own", owner)
	}
	to := b.compileTarget(t, owner)
	if from < 0 {
		return nil
	}
	if fn := b.def.states[from]; fn.typ.pseudo() {
		b.fail("%s: %s %v can't have transitions of its own", owner, fn.typ, fn.id)
		return nil
	}
	return &transition[S, K, E, C, F]{spec: t, from: from, to: to, name: name, owner: owner, region: b.def.regionOf(from)}
}

// compileTarget checks the fields each transition type takes, and returns
// the target's index, or -1.
func (b *builder[S, K, E, C, F]) compileTarget(t *TransitionSpec[S, K, E, C, F], owner string) int {
	var zero S
	switch t.Type {
	case Normal:
		if t.To == zero {
			b.fail("%s: a normal transition needs a To", owner)
			return -1
		}
		if t.To == t.From {
			b.fail("%s: a transition to its own source is spelt Reenter", owner)
		}
	case Internal, Ignore:
		if t.To != zero {
			b.fail("%s: an %s transition has no To", owner, t.Type)
		}
		if t.Type == Ignore && (len(t.Do) > 0 || len(t.Emit) > 0) {
			b.fail("%s: an ignore has no actions or effects", owner)
		}
		return -1
	case Reenter:
		if t.To == zero {
			return -1
		}
	default:
		b.fail("%s: unknown transition type %d", owner, int(t.Type))
		return -1
	}
	return b.lookup(t.To, "target", owner)
}

// checkGroup enforces exclusive guards for one state and event kind: no two
// unguarded transitions, no unguarded one beside guarded ones (that's what
// Else is for), and at most one Else, beside at least one guarded transition.
func (b *builder[S, K, E, C, F]) checkGroup(key stateKind[K], idx []int) {
	var guarded, unguarded, elses int
	for _, i := range idx {
		t := b.def.trans[i].spec
		switch {
		case t.Else:
			elses++
		case t.When.set():
			guarded++
		default:
			unguarded++
		}
	}
	id := b.def.states[key.state].id
	switch {
	case unguarded > 1:
		b.fail("state %v has %d unguarded transitions on %v; at most one", id, unguarded, key.kind)
	case unguarded == 1 && len(idx) > 1:
		b.fail("state %v has an unguarded transition on %v beside others; use Else", id, key.kind)
	case elses > 1:
		b.fail("state %v has %d Else transitions on %v; at most one", id, elses, key.kind)
	case elses == 1 && guarded == 0:
		b.fail("state %v has an Else on %v with no guarded transition beside it", id, key.kind)
	}
}

// routes lists the final targets a target leads to through choices: every
// branch of every choice on the way. A cycle through choices is reported,
// once, and its routes cut.
func (b *builder[S, K, E, C, F]) routes(target int, onPath map[int]bool, cycles map[int]bool) []int {
	n := b.def.states[target]
	if n.typ != Choice {
		return []int{target}
	}
	if onPath[target] {
		if !cycles[target] {
			cycles[target] = true
			b.fail("choice %v is in a cycle of choices", n.id)
		}
		return nil
	}
	onPath[target] = true
	defer delete(onPath, target)
	var out []int
	for _, br := range n.branches {
		if br.to >= 0 {
			out = append(out, b.routes(br.to, onPath, cycles)...)
		}
	}
	return out
}

// checkRoutes applies the static rules to every route a transition can take
// through choices.
func (b *builder[S, K, E, C, F]) checkRoutes() {
	cycles := map[int]bool{}
	for _, t := range b.def.trans {
		b.checkRegionReenter(t)
		if t.to < 0 {
			continue
		}
		for _, target := range b.routes(t.to, map[int]bool{}, cycles) {
			b.checkRoute(t, target)
		}
	}
	// A choice nothing targets is still checked for cycles.
	for _, i := range b.declared {
		if b.def.states[i].typ == Choice {
			b.routes(i, map[int]bool{}, cycles)
		}
	}
}

func (b *builder[S, K, E, C, F]) checkRegionReenter(t *transition[S, K, E, C, F]) {
	if t.spec.Type == Reenter && b.isRegion(t.from) {
		b.fail("%s: a reenter on a region would reset the parallel state's other regions", t.owner)
	}
}

func (b *builder[S, K, E, C, F]) isRegion(s int) bool {
	p := b.def.states[s].parent
	return p >= 0 && b.def.states[p].typ == Parallel
}

func (b *builder[S, K, E, C, F]) checkRoute(t *transition[S, K, E, C, F], target int) {
	d := b.def
	tn := d.states[target]
	if lca := d.lca(t.from, target); d.states[lca].typ == Parallel && lca != t.from && lca != target {
		b.fail("%s: %v and %v are in different regions of %v", t.owner, d.states[t.from].id, tn.id, d.states[lca].id)
	}
	if b.isRegion(target) && d.within(t.from, target) {
		b.fail("%s: a transition into region %v from inside it would reset the other regions", t.owner, tn.id)
	}
	if t.spec.Type == Reenter && !d.within(target, t.from) {
		b.fail("%s: a reenter's target %v isn't inside its source", t.owner, tn.id)
	}
	if tn.typ.history() && t.spec.Type != Reenter && d.within(t.from, tn.parent) {
		b.fail("%s: a transition into %v's history from inside it doesn't exit it, so would land on a stale record; use Reenter with To", t.owner, d.states[tn.parent].id)
	}
}

// lca is the lowest common ancestor of a and b, either of them included.
func (d *Definition[S, K, E, C, F]) lca(a, b int) int {
	for d.states[a].depth > d.states[b].depth {
		a = d.states[a].parent
	}
	for d.states[b].depth > d.states[a].depth {
		b = d.states[b].parent
	}
	for a != b {
		a, b = d.states[a].parent, d.states[b].parent
	}
	return a
}
