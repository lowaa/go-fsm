package statechart

import (
	"fmt"
	"strings"
)

func (b *builder[S, K, E, C, F]) compileStates() {
	for _, i := range b.declared { // so problems come in declaration order
		n := b.def.states[i]
		b.checkActions(n.entry, n.id)
		b.checkActions(n.exit, n.id)
		b.checkStateFields(n)
		switch n.typ {
		case Leaf:
			if len(n.children) > 0 {
				b.fail("leaf %v has children; make it a composite", n.id)
			}
		case Composite:
			b.compileComposite(n)
		case Parallel:
			b.compileParallel(n)
		case Choice:
			b.compileChoice(n)
		case DeepHistory, ShallowHistory:
			b.compileHistory(i, n)
		default:
			b.fail("state %v has an unknown type %d", n.id, int(n.typ))
		}
	}
}

// checkStateFields reports fields that don't apply to the state's type: the
// struct has every type's fields, so a misplaced one compiles.
func (b *builder[S, K, E, C, F]) checkStateFields(n *node[S, E, C, F]) {
	var zero S
	if n.spec.Initial != zero && n.typ != Composite {
		b.fail("%s %v has an Initial, which only a composite takes", n.typ, n.id)
	}
	if n.spec.Default != zero && !n.typ.history() {
		b.fail("%s %v has a Default, which only a history state takes", n.typ, n.id)
	}
	if len(n.spec.Branches) > 0 && n.typ != Choice {
		b.fail("%s %v has Branches, which only a choice takes", n.typ, n.id)
	}
	if n.typ.pseudo() && (len(n.entry) > 0 || len(n.exit) > 0) {
		b.fail("%s %v has entry or exit actions, but is never active", n.typ, n.id)
	}
	if n.typ.pseudo() && len(n.children) > 0 {
		b.fail("%s %v has children", n.typ, n.id)
	}
}

func (b *builder[S, K, E, C, F]) compileComposite(n *node[S, E, C, F]) {
	var zero S
	if n.spec.Initial == zero {
		b.fail("composite %v has no Initial", n.id)
		return
	}
	init := b.lookup(n.spec.Initial, "initial", n.id)
	if init < 0 {
		return
	}
	in := b.def.states[init]
	switch {
	case in.parent != b.def.index[n.id]:
		b.fail("composite %v: its initial %v isn't its child", n.id, in.id)
	case in.typ.pseudo():
		b.fail("composite %v: its initial %v is a %s; an entry with no transition can't go through one", n.id, in.id, in.typ)
	default:
		n.initial = init
	}
}

func (b *builder[S, K, E, C, F]) compileParallel(n *node[S, E, C, F]) {
	if len(n.children) < 2 {
		b.fail("parallel %v has %d regions; it needs at least two", n.id, len(n.children))
	}
	for _, c := range n.children {
		if r := b.def.states[c]; r.typ != Composite {
			b.fail("parallel %v: its region %v is a %s; a region must be a composite", n.id, r.id, r.typ)
		}
	}
}

func (b *builder[S, K, E, C, F]) compileChoice(n *node[S, E, C, F]) {
	if len(n.spec.Branches) == 0 {
		b.fail("choice %v has no branches", n.id)
		return
	}
	last := len(n.spec.Branches) - 1
	for j, br := range n.spec.Branches {
		// Numbered from 1, as the diagram, the listing and Taken number them.
		owner := fmt.Sprintf("choice %v branch %d", n.id, j+1)
		b.checkGuard(br.When, owner)
		switch {
		case j < last && !br.When.set():
			b.fail("%s has no guard, but only the last may go without", owner)
		case j == last && br.When.set():
			b.fail("%s, the last, has a guard; the last must have none, so the choice is total", owner)
		}
		b.checkActions(br.Do, owner)
		if strings.ContainsAny(br.Name, "\r\n") {
			b.fail("%s: its Name has a line break, which would split the diagram and the listing", owner)
		}
		name := br.Name
		if name == "" {
			name = fmt.Sprintf("%v --%d--> %v", n.id, j+1, br.To)
		}
		to := b.lookup(br.To, "branch target", owner)
		n.branches = append(n.branches, branch[S, E, C, F]{spec: &n.spec.Branches[j], when: br.When, to: to, name: name})
	}
}

func (b *builder[S, K, E, C, F]) compileHistory(i int, n *node[S, E, C, F]) {
	if n.parent < 0 {
		b.fail("history %v has no parent", n.id)
		return
	}
	p := b.def.states[n.parent]
	if p.typ != Composite {
		b.fail("history %v: its parent %v is a %s; history belongs to a composite", n.id, p.id, p.typ)
		return
	}
	slot := &p.shallowH
	if n.typ == DeepHistory {
		slot = &p.deepH
	}
	if *slot >= 0 {
		b.fail("composite %v has more than one %s state", p.id, n.typ)
		return
	}
	*slot = i
	b.compileHistoryDefault(n, p)
}

func (b *builder[S, K, E, C, F]) compileHistoryDefault(n, p *node[S, E, C, F]) {
	var zero S
	if n.spec.Default == zero {
		return
	}
	d := b.lookup(n.spec.Default, "default", n.id)
	if d < 0 {
		return
	}
	dn := b.def.states[d]
	switch {
	case dn.typ.pseudo():
		b.fail("history %v: its Default %v is a %s", n.id, dn.id, dn.typ)
	case n.typ == ShallowHistory && dn.parent != n.parent:
		b.fail("shallow history %v: its Default %v isn't a direct child of %v", n.id, dn.id, p.id)
	case !b.def.inside(d, n.parent):
		b.fail("deep history %v: its Default %v isn't inside %v", n.id, dn.id, p.id)
	default:
		n.deflt = d
	}
}

// inside reports whether s is a proper descendant of anc.
func (d *Definition[S, K, E, C, F]) inside(s, anc int) bool {
	for p := d.states[s].parent; p >= 0; p = d.states[p].parent {
		if p == anc {
			return true
		}
	}
	return false
}

// within reports whether s is anc or inside it.
func (d *Definition[S, K, E, C, F]) within(s, anc int) bool {
	return s == anc || d.inside(s, anc)
}
