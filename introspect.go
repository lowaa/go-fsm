package statechart

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var mermaidIdent = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// edgeParts is what the diagram and the listing both say about a transition,
// so the two can't disagree about it.
type edgeParts struct {
	name    string // the transition's own name, when it has one
	kind    string
	qual    string // "(internal)", "(reenter)", "(ignore)", or ""
	guard   string
	actions []string
	effects []string
}

// bare is the kind and its qualifier, without the transition's name.
func (p *edgeParts) bare() string {
	if p.qual == "" {
		return p.kind
	}
	return p.kind + " " + p.qual
}

// head is bare, led by the transition's name when it has one.
func (p *edgeParts) head() string {
	if p.name == "" {
		return p.bare()
	}
	return p.name + ": " + p.bare()
}

// label is what Describe puts before a transition's "on".
func (p *edgeParts) label() string {
	if p.name == "" {
		return ""
	}
	return p.name + ": "
}

// body is the guard, the action names and the static effects, each only when
// set. doWord introduces the actions.
func (p *edgeParts) body(doWord string) string {
	var sb strings.Builder
	if p.guard != "" {
		fmt.Fprintf(&sb, " [%s]", p.guard)
	}
	if len(p.actions) > 0 {
		fmt.Fprintf(&sb, " %s %s", doWord, strings.Join(p.actions, ", "))
	}
	if len(p.effects) > 0 {
		fmt.Fprintf(&sb, " emit %s", strings.Join(p.effects, ", "))
	}
	return sb.String()
}

func (d *Definition[S, K, E, C, F]) parts(t *transition[S, K, E, C, F]) *edgeParts {
	p := &edgeParts{name: t.spec.Name, kind: fmt.Sprint(t.spec.On)}
	switch t.spec.Type {
	case Internal:
		p.qual = "(internal)"
	case Reenter:
		p.qual = "(reenter)"
	case Ignore:
		p.qual = "(ignore)"
	}
	switch {
	case t.spec.Else:
		p.guard = "else"
	case t.spec.When.set():
		p.guard = t.spec.When.Name
	}
	for _, a := range t.spec.Do {
		p.actions = append(p.actions, a.Name)
	}
	for _, f := range t.spec.Emit {
		p.effects = append(p.effects, fmt.Sprintf("%T", f))
	}
	return p
}

// target is where a transition's edge is drawn to: its source for the types
// that have no To.
func (t *transition[S, K, E, C, F]) target() int {
	if t.to < 0 {
		return t.from
	}
	return t.to
}

// branchLabel is a branch's number and guard, led by its name when it has
// one, then its actions and effects. doWord introduces the actions.
func (d *Definition[S, K, E, C, F]) branchLabel(i int, b *branch[S, E, C, F], doWord string) string {
	guard := "else" // the last, the only one Define lets go without a guard
	if b.when.set() {
		guard = b.when.Name
	}
	p := &edgeParts{}
	for _, a := range b.spec.Do {
		p.actions = append(p.actions, a.Name)
	}
	for _, f := range b.spec.Emit {
		p.effects = append(p.effects, fmt.Sprintf("%T", f))
	}
	name := ""
	if b.spec.Name != "" {
		name = b.spec.Name + ": "
	}
	return fmt.Sprintf("%d. %s%s%s", i+1, name, guard, p.body(doWord))
}

// mid is the state's Mermaid identifier: its ID when that is a plain
// identifier, else s<order>, with the ID shown as the label.
func (d *Definition[S, K, E, C, F]) mid(n *node[S, E, C, F]) string {
	s := fmt.Sprint(n.id)
	if mermaidIdent.MatchString(s) {
		return s
	}
	return fmt.Sprintf("s%d", n.order)
}

// MermaidOption changes what Mermaid draws.
type MermaidOption func(*mermaidOptions)

type mermaidOptions struct{ ignores bool }

// ShowIgnores draws Ignore transitions, which Mermaid otherwise leaves out:
// each is a self-loop saying nothing happens, and in a large definition they
// bury the edges that do something.
func ShowIgnores() MermaidOption { return func(o *mermaidOptions) { o.ignores = true } }

// Mermaid draws the definition as a stateDiagram-v2, without its Ignore
// transitions unless ShowIgnores is given. States come in document order and
// transitions in declaration order, so the same definition always gives the
// same text.
func (d *Definition[S, K, E, C, F]) Mermaid(opts ...MermaidOption) string {
	r := &mermaidWriter[S, K, E, C, F]{d: d}
	for _, o := range opts {
		o(&r.opts)
	}
	r.line(0, "stateDiagram-v2")
	r.state(d.states[d.root], 1)
	r.edges()
	r.unused()
	return r.sb.String()
}

type mermaidWriter[S, K comparable, E HasKind[K], C Cloner[C], F any] struct {
	d    *Definition[S, K, E, C, F]
	opts mermaidOptions
	sb   strings.Builder
}

func (r *mermaidWriter[S, K, E, C, F]) line(depth int, format string, args ...any) {
	r.sb.WriteString(strings.Repeat("    ", depth))
	fmt.Fprintf(&r.sb, format, args...)
	r.sb.WriteByte('\n')
}

func (r *mermaidWriter[S, K, E, C, F]) mid(i int) string { return r.d.mid(r.d.states[i]) }

func quote(s string) string { return strings.ReplaceAll(s, `"`, "'") }

// alias names a state whose ID isn't a Mermaid identifier. It reports whether
// it did.
func (r *mermaidWriter[S, K, E, C, F]) alias(n *node[S, E, C, F], depth int) bool {
	id := r.d.mid(n)
	if id == fmt.Sprint(n.id) {
		return false
	}
	r.line(depth, "state %q as %s", quote(fmt.Sprint(n.id)), id)
	return true
}

func (r *mermaidWriter[S, K, E, C, F]) state(n *node[S, E, C, F], depth int) {
	switch n.typ {
	case Composite, Parallel:
		r.block(n, depth)
	default:
		r.simple(n, depth)
	}
}

func (r *mermaidWriter[S, K, E, C, F]) simple(n *node[S, E, C, F], depth int) {
	id := r.d.mid(n)
	switch n.typ {
	case DeepHistory:
		r.line(depth, `state "H*" as %s`, id)
	case ShallowHistory:
		r.line(depth, `state "H" as %s`, id)
	case Choice:
		r.alias(n, depth)
		r.line(depth, "state %s <<choice>>", id)
	default:
		if !r.alias(n, depth) {
			r.line(depth, "%s", id)
		}
	}
}

func (r *mermaidWriter[S, K, E, C, F]) block(n *node[S, E, C, F], depth int) {
	r.alias(n, depth)
	r.line(depth, "state %s {", r.d.mid(n))
	if n.typ == Composite {
		r.line(depth+1, "[*] --> %s", r.mid(n.initial))
	}
	for i, c := range n.children {
		if n.typ == Parallel && i > 0 {
			r.line(depth+1, "--")
		}
		r.state(r.d.states[c], depth+1)
	}
	r.line(depth, "}")
}

func (r *mermaidWriter[S, K, E, C, F]) edges() {
	for _, t := range r.d.trans {
		if t.spec.Type == Ignore && !r.opts.ignores {
			continue
		}
		p := r.d.parts(t)
		r.line(1, "%s --> %s : %s%s", r.mid(t.from), r.mid(t.target()), p.head(), p.body("/"))
	}
	for i := range r.d.states { // index order is document order
		n := r.d.states[i]
		for j := range n.branches {
			b := &n.branches[j]
			label := r.d.branchLabel(j, b, "/")
			r.line(1, "%s --> %s : %s", r.d.mid(n), r.mid(b.to), label)
		}
	}
}

func (r *mermaidWriter[S, K, E, C, F]) unused() {
	first := true
	for i := range r.d.states { // index order is document order
		n := r.d.states[i]
		if !n.unused {
			continue
		}
		if first {
			r.line(1, "classDef unused stroke-dasharray: 5 5")
			first = false
		}
		r.line(1, "class %s unused", r.d.mid(n))
	}
}

// States lists every state's ID in document order: the root first, then
// each state's children as declared, depth first. Pseudo-states are
// included.
func (d *Definition[S, K, E, C, F]) States() []S {
	out := make([]S, 0, len(d.states))
	for i := range d.states { // index order is document order
		out = append(out, d.states[i].id)
	}
	return out
}

// Inside reports whether s is a proper descendant of anc. It is false when
// either isn't a state of the definition.
func (d *Definition[S, K, E, C, F]) Inside(s, anc S) bool {
	i, ok := d.index[s]
	a, ok2 := d.index[anc]
	return ok && ok2 && d.inside(i, a)
}

// Fallbacks lists, in the order their first transitions are declared, the
// event kinds that a state, and a state inside a parallel state at or below
// it, both take a transition on, ignores aside. Only an event of such a kind,
// fired or raised, can run a transition beside one inside its source, as a
// fallback declared above a parallel state does beside a region's own:
// charttest.Exhaust watches for that when the list isn't empty.
func (d *Definition[S, K, E, C, F]) Fallbacks() []K {
	return slices.Clone(d.fallbacks)
}

// Describe lists the definition as text: the state tree, two spaces per
// level, with each state's transitions or branches under it, then its
// children. Order is the same as Mermaid's.
func (d *Definition[S, K, E, C, F]) Describe() string {
	var sb strings.Builder
	byFrom := map[int][]*transition[S, K, E, C, F]{}
	for _, t := range d.trans {
		byFrom[t.from] = append(byFrom[t.from], t)
	}
	d.describe(&sb, d.root, 0, byFrom)
	return sb.String()
}

func (d *Definition[S, K, E, C, F]) describe(sb *strings.Builder, i, depth int, byFrom map[int][]*transition[S, K, E, C, F]) {
	n := d.states[i]
	pad := strings.Repeat("  ", depth)
	fmt.Fprintf(sb, "%s%v (%s)%s\n", pad, n.id, n.typ, d.stateNotes(n))
	inner := pad + "  "
	for _, t := range byFrom[i] {
		fmt.Fprintf(sb, "%s%s\n", inner, d.describeTransition(t))
	}
	for j := range n.branches {
		b := &n.branches[j]
		fmt.Fprintf(sb, "%s%s -> %v\n", inner, d.branchLabel(j, b, "do"), d.states[b.to].id)
	}
	for _, c := range n.children {
		d.describe(sb, c, depth+1, byFrom)
	}
}

func (d *Definition[S, K, E, C, F]) stateNotes(n *node[S, E, C, F]) string {
	var s string
	switch { // a composite has an initial, a history state a default
	case n.initial >= 0:
		s = fmt.Sprintf(" initial %v", d.states[n.initial].id)
	case n.deflt >= 0:
		s = fmt.Sprintf(" default %v", d.states[n.deflt].id)
	}
	if n.unused {
		s += " unused"
	}
	return s
}

func (d *Definition[S, K, E, C, F]) describeTransition(t *transition[S, K, E, C, F]) string {
	p := d.parts(t)
	var head string
	switch {
	case t.spec.Type == Normal:
		head = fmt.Sprintf("on %s -> %v", p.kind, d.states[t.to].id)
	case t.spec.Type == Reenter && t.to >= 0:
		head = fmt.Sprintf("on %s -> %v %s", p.kind, d.states[t.to].id, p.qual)
	default:
		head = "on " + p.bare()
	}
	return p.label() + head + p.body("do")
}
