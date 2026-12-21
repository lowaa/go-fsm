package statechart

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
)

// The generator builds random valid definitions, so tests can run the engine
// over shapes no one thought to write: nested parallel states, history inside
// regions, chains of choices, guards that read other regions. Each
// transition is kept only if Define accepts the spec, reachability aside, so
// Define is the generator's filter; then the states nothing leads to are
// marked Unused, which only exempts them from the reachability check.
//
// So the generator leans on Define's error: its shape, which specProblems
// panics over if it changes, and the wording of errUnreachable, without
// which markUnused panics, as the spec never settles.
// A change to Define's rules that leaves the generated machines hardly
// moving fails TestTrace's count of those that do. Any change to them
// changes which definitions are generated, and so the golden trace.

type gctx struct {
	Log     []string
	Balance map[string]int // entries minus exits, per state
	N       int
}

func (c *gctx) Clone() *gctx {
	return &gctx{Log: slices.Clone(c.Log), Balance: maps.Clone(c.Balance), N: c.N}
}

type (
	gspec  = Spec[string, string, ev, *gctx, string]
	gstate = StateSpec[string, ev, *gctx, string]
	gtrans = TransitionSpec[string, string, ev, *gctx, string]
	gbr    = BranchSpec[string, ev, *gctx, string]
	gguard = Guard[string, ev, *gctx]
	gact   = Action[string, ev, *gctx, string]
	gout   = Out[string, ev, string]
	gdef   = Definition[string, string, ev, *gctx, string]
	gmach  = Machine[string, string, ev, *gctx, string]
)

// genKinds are the event kinds generated transitions use, and the events a
// run fires.
var genKinds = []string{"a", "b", "c", "d", "e"}

// seeded is the generator's randomness, derived from PCG's raw output by
// hand: math/rand/v2 fixes PCG's algorithm, but not how IntN, Shuffle and
// Perm use it, and a Go release that changed those would rewrite every
// generated definition, which would look like a change to the engine.
type seeded struct{ src *rand.PCG }

func newSeeded(seed, stream uint64) *seeded { return &seeded{src: rand.NewPCG(seed, stream)} }

// IntN is slightly biased for n that isn't a power of two, which a test
// generator doesn't mind.
func (r *seeded) IntN(n int) int   { return int(r.src.Uint64() % uint64(n)) }
func (r *seeded) Float64() float64 { return float64(r.src.Uint64()>>11) / (1 << 53) }
func (r *seeded) Perm(n int) []int {
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	r.Shuffle(n, func(i, j int) { p[i], p[j] = p[j], p[i] })
	return p
}

func (r *seeded) Shuffle(n int, swap func(i, j int)) {
	for i := n - 1; i > 0; i-- {
		swap(i, r.IntN(i+1))
	}
}

type generator struct {
	rng  *seeded
	spec *gspec
	n    int
	real []string // states that aren't pseudo-states
	// reached is roughly what a run can reach: the initial configuration and
	// what the transitions so far enter. Sources are mostly picked from it,
	// so most transitions can fire. descended is what reach has entered by
	// default, as an ancestor of a target is active without being.
	reached, descended map[string]bool
}

// reach adds to reached what entering id makes active: its ancestors, the
// other regions of any parallel one, and its default entry. Through a choice
// or history it adds every branch and the default, as either may be taken.
func (g *generator) reach(id string) {
	for p := id; p != ""; p = g.state(p).Parent {
		g.reached[p] = true
		if par := g.state(p).Parent; par != "" && g.state(par).Type == Parallel {
			for _, c := range g.spec.States {
				if c.Parent == par && c.ID != p {
					g.descend(c.ID)
				}
			}
		}
	}
	g.descend(id)
}

func (g *generator) descend(id string) {
	if g.descended[id] {
		return
	}
	g.descended[id], g.reached[id] = true, true
	s := g.state(id)
	switch s.Type {
	case Composite:
		g.descend(s.Initial)
	case Parallel:
		for _, c := range g.spec.States {
			if c.Parent == id {
				g.descend(c.ID)
			}
		}
	case Choice:
		for _, b := range s.Branches {
			g.reach(b.To)
		}
	case DeepHistory, ShallowHistory:
		if s.Default != "" {
			g.reach(s.Default)
		} else {
			g.descend(g.state(s.Parent).Initial)
		}
	case Leaf:
	}
}

func (g *generator) state(id string) *gstate {
	i := slices.IndexFunc(g.spec.States, func(s gstate) bool { return s.ID == id })
	return &g.spec.States[i]
}

// source is mostly a reachable state, and most often a reachable leaf: a
// transition from high in the tree catches every event below it, and moves
// the machine less.
func (g *generator) source() string {
	var leaves, rest []string
	for _, s := range g.spec.States {
		switch {
		case s.Type.pseudo() || !g.reached[s.ID]:
		case s.Type == Leaf:
			leaves = append(leaves, s.ID)
		default:
			rest = append(rest, s.ID)
		}
	}
	switch r := g.rng.Float64(); {
	case r < 0.6 && len(leaves) > 0:
		return g.pick(leaves)
	case r < 0.8 && len(rest) > 0:
		return g.pick(rest)
	}
	return g.pick(g.real)
}

// minStates is the fewest real states a generated definition has: smaller
// trees have too little room to move for a run to test much.
const minStates = 6

// genSpec makes the random definition for seed.
func genSpec(seed uint64) (*gspec, *gdef) {
	var g *generator
	for stream := uint64(0x9e3779b97f4a7c15); g == nil || len(g.real) < minStates; stream++ {
		g = &generator{rng: newSeeded(seed, stream), spec: &gspec{}}
		if g.chance(0.2) { // a parallel root is legal too
			g.spec.Root = g.parallel("", 0)
		} else {
			g.spec.Root = g.composite("", 0)
		}
	}
	g.choices()
	g.reached, g.descended = map[string]bool{}, map[string]bool{}
	g.reach(g.spec.Root)
	for range 4 * len(g.real) {
		t := g.transition(g.source())
		g.spec.Transitions = append(g.spec.Transitions, t)
		if !validButReach(g.spec) {
			g.spec.Transitions = g.spec.Transitions[:len(g.spec.Transitions)-1]
			continue
		}
		if t.To != "" {
			g.reach(t.To)
		}
	}
	g.enterPseudo()
	// Declare the states out of document order, so the engine's ordering
	// can't lean on the order they were declared in.
	g.rng.Shuffle(len(g.spec.States), func(i, j int) {
		g.spec.States[i], g.spec.States[j] = g.spec.States[j], g.spec.States[i]
	})
	return g.spec, g.markUnused()
}

const errUnreachable = " can't be reached from the initial configuration"

// specProblems is each problem Define found, or nil.
func specProblems(spec *gspec) []string {
	_, err := Define(spec)
	if err == nil {
		return nil
	}
	// Define's error is ErrInvalidSpec wrapping a join of the problems. If
	// that shape changes, this says so, rather than the trace changing.
	type multi interface{ Unwrap() []error }
	outer, ok := err.(multi)
	if !ok {
		panic(fmt.Sprintf("the generator expects Define's error to wrap a join: %v", err))
	}
	var out []string
	for _, e := range outer.Unwrap() {
		if j, ok := e.(multi); ok {
			for _, p := range j.Unwrap() {
				out = append(out, p.Error())
			}
		}
	}
	if len(out) == 0 {
		panic(fmt.Sprintf("the generator expects Define's error to list its problems: %v", err))
	}
	return out
}

// validButReach reports whether Define's only problems, if any, are states
// nothing reaches, which markUnused settles at the end. Nothing is marked
// Unused before then, so no other reachability problem can come up.
func validButReach(spec *gspec) bool {
	for _, p := range specProblems(spec) {
		if !strings.Contains(p, errUnreachable) {
			return false
		}
	}
	return true
}

// markUnused marks the states Define says nothing reaches, until it accepts
// the spec: marking one exempts what it leads to, which may then need its
// marker taken off.
func (g *generator) markUnused() *gdef {
	for range 20 {
		problems := specProblems(g.spec)
		if problems == nil {
			return must(Define(g.spec))
		}
		for _, p := range problems {
			id := strings.Fields(p)[1] // "state <id> ..."
			i := slices.IndexFunc(g.spec.States, func(s gstate) bool { return s.ID == id })
			g.spec.States[i].Unused = strings.Contains(p, errUnreachable)
		}
	}
	panic(fmt.Sprintf("the generated spec never settled: %q", specProblems(g.spec)))
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func (g *generator) id(prefix string) string {
	g.n++
	return prefix + strconv.Itoa(g.n)
}

func (g *generator) pick(xs []string) string { return xs[g.rng.IntN(len(xs))] }
func (g *generator) chance(p float64) bool   { return g.rng.Float64() < p }

// add declares a state, with entry and exit actions that count and log it.
func (g *generator) add(s gstate) string {
	if !s.Type.pseudo() {
		id := s.ID
		// An entry action sees the new configuration and an exit action the
		// old; both log whether the state is exited, which is the same in
		// every action of the step.
		in := gact{Name: "in", Fn: func(ctx context.Context, c *gctx, e ev, o gout) {
			c.Balance[id]++
			c.Log = append(c.Log, fmt.Sprintf("in:%s%s reentered=%v", id, sees(ctx, e, o), o.Exited(id)))
		}}
		out := gact{Name: "out", Fn: func(ctx context.Context, c *gctx, e ev, o gout) {
			c.Balance[id]--
			c.Log = append(c.Log, fmt.Sprintf("out:%s%s exited=%v", id, sees(ctx, e, o), o.Exited(id)))
		}}
		s.Entry, s.Exit = []gact{in}, []gact{out}
		if g.chance(0.3) { // a second action, so the order within a list shows
			s.Entry = append(s.Entry, gact{Name: "emit", Fn: func(ctx context.Context, c *gctx, e ev, o gout) {
				c.Log = append(c.Log, "emit:"+id+sees(ctx, e, o))
				o.Emit("e:" + id)
			}})
		}
		if g.chance(0.03) {
			s.Entry = append(s.Entry, g.raiseAct())
		}
		if g.chance(0.03) {
			s.Exit = append(s.Exit, g.raiseAct())
		}
		g.real = append(g.real, id)
	}
	g.spec.States = append(g.spec.States, s)
	return s.ID
}

// composite declares a composite and what's inside it; depth bounds the tree.
func (g *generator) composite(parent string, depth int) string {
	id := g.id("C")
	i := len(g.spec.States)
	g.add(gstate{ID: id, Parent: parent, Type: Composite})
	var kids []string
	n := 1 + g.rng.IntN(3)
	if depth == 0 {
		n = 2 + g.rng.IntN(3) // a root with room to move
	}
	for range n {
		kids = append(kids, g.child(id, depth+1))
	}
	g.spec.States[i].Initial = g.pick(kids)
	switch r := g.rng.Float64(); {
	case r < 0.1: // both: a shallow history over a deep record
		g.history(id, DeepHistory, kids)
		g.history(id, ShallowHistory, kids)
	case r < 0.35:
		typ := ShallowHistory
		if g.chance(0.5) {
			typ = DeepHistory
		}
		g.history(id, typ, kids)
	}
	return id
}

func (g *generator) history(parent string, typ StateType, kids []string) {
	h := gstate{ID: g.id("H"), Parent: parent, Type: typ}
	if g.chance(0.5) {
		h.Default = g.pick(kids)
	}
	g.add(h)
}

func (g *generator) child(parent string, depth int) string {
	switch r := g.rng.Float64(); {
	case depth < 4 && r < 0.25:
		return g.composite(parent, depth)
	case depth < 3 && r < 0.4:
		return g.parallel(parent, depth)
	}
	return g.add(gstate{ID: g.id("L"), Parent: parent})
}

func (g *generator) parallel(parent string, depth int) string {
	id := g.add(gstate{ID: g.id("P"), Parent: parent, Type: Parallel})
	for range 2 + g.rng.IntN(2) {
		g.composite(id, depth+1)
	}
	return id
}

// choices adds a few choice states to composites, each tried only if the
// spec stays valid: a choice can't be a parallel state's child.
func (g *generator) choices() {
	var composites []string
	for _, s := range g.spec.States {
		if s.Type == Composite {
			composites = append(composites, s.ID)
		}
	}
	for range g.rng.IntN(3) {
		saved := slices.Clone(g.spec.States)
		g.add(gstate{ID: g.id("X"), Parent: g.pick(composites), Type: Choice, Branches: g.branches()})
		if !validButReach(g.spec) {
			g.spec.States = saved
		}
	}
}

func (g *generator) branches() []gbr {
	n := 1 + g.rng.IntN(3)
	out := make([]gbr, n)
	for i := range out {
		b := gbr{To: g.target()}
		if i < n-1 {
			b.When = g.guard()
		}
		if g.chance(0.5) {
			b.Name = fmt.Sprintf("br%d", i+1)
			b.Do = []gact{g.logAct("branch "+b.Name, "")}
		}
		if g.chance(0.15) {
			b.Do = append(b.Do, g.raiseAct())
		}
		if g.chance(0.3) {
			b.Emit = []string{"branch-effect"}
		}
		out[i] = b
	}
	return out
}

// enterPseudo gives each choice and history state two ways in from leaves
// a run can reach, where they're legal. Most random transitions into them
// are rejected, as crossing regions or as a history entered from inside,
// and one way in is seldom taken in a short run; yet these states have the
// most to test.
func (g *generator) enterPseudo() {
	for _, p := range slices.Clone(g.spec.States) {
		if !p.Type.pseudo() {
			continue
		}
		var leaves []string // afresh, as each way in reaches more
		for _, s := range g.spec.States {
			if s.Type == Leaf && g.reached[s.ID] {
				leaves = append(leaves, s.ID)
			}
		}
		ways := 0
		for _, i := range g.rng.Perm(len(leaves)) {
			// Unguarded, so the way in isn't behind a guard that can't hold.
			t := g.transition(leaves[i])
			t.Type, t.To, t.When, t.Else = Normal, p.ID, gguard{}, false
			g.spec.Transitions = append(g.spec.Transitions, t)
			if !validButReach(g.spec) {
				g.spec.Transitions = g.spec.Transitions[:len(g.spec.Transitions)-1]
				continue
			}
			g.reach(p.ID)
			if ways++; ways == 2 {
				break
			}
		}
	}
}

// target is any state but the root, with choices and history states picked
// more often than their share, as they're few and have the most to test:
// one nothing reaches yet first, or it's left Unused and never runs.
func (g *generator) target() string {
	var pseudo, unreached []string
	for _, s := range g.spec.States {
		if s.Type.pseudo() {
			pseudo = append(pseudo, s.ID)
			if !g.reached[s.ID] {
				unreached = append(unreached, s.ID)
			}
		}
	}
	if len(pseudo) > 0 && g.chance(0.25) {
		if len(unreached) > 0 {
			return g.pick(unreached)
		}
		return g.pick(pseudo)
	}
	for {
		if s := g.pick(g.real); s != g.spec.Root {
			return s
		}
	}
}

func (g *generator) guard() gguard {
	switch g.rng.IntN(3) {
	case 0:
		n := g.rng.IntN(3)
		return gguard{Name: "n is " + strconv.Itoa(n), Fn: func(_ *gctx, e ev, _ View[string]) bool { return e.n == n }}
	case 1:
		return gguard{Name: "N is odd", Fn: func(c *gctx, _ ev, _ View[string]) bool { return c.N%2 == 1 }}
	}
	s := g.pick(g.real)
	return gguard{Name: "in " + s, Fn: func(_ *gctx, _ ev, in View[string]) bool { return in.Is(s) }}
}

// logAct logs what it sees, counts, notes and emits. from is the state
// whose exit it reports, if any.
func (g *generator) logAct(name, from string) gact {
	return gact{Name: name, Fn: func(ctx context.Context, c *gctx, e ev, o gout) {
		line := name + sees(ctx, e, o)
		if from != "" {
			line += fmt.Sprintf(" exited=%v", o.Exited(from))
		}
		c.Log = append(c.Log, line)
		c.N++
		o.Note(name)
		o.Emit(name)
	}}
}

func (g *generator) raiseAct() gact {
	kind := g.pick(genKinds)
	name := "raise " + kind
	return gact{Name: name, Fn: func(ctx context.Context, c *gctx, e ev, o gout) {
		c.Log = append(c.Log, name+sees(ctx, e, o))
		o.Raise(ev{kind: kind})
		o.Note(name) // from entry and exit actions too, which say where they came from differently
	}}
}

// traceKey marks the context a run passes the engine, which every action
// must be given.
type traceKey struct{}

// sees is what every action logs: the event it's given, the configuration
// it sees, and whether the context is the caller's.
func sees(ctx context.Context, e ev, o gout) string {
	s := fmt.Sprintf(" on %s/%d sees %s", e.kind, e.n, strings.Join(o.Configuration(), ","))
	if ctx.Value(traceKey{}) == nil {
		s += " WITHOUT THE CALLER'S CONTEXT"
	}
	return s
}

func (g *generator) transition(from string) gtrans {
	t := gtrans{From: from, On: g.pick(genKinds)}
	switch r := g.rng.Float64(); {
	case r < 0.12:
		t.Type = Internal
	case r < 0.25:
		t.Type = Reenter
		if g.chance(0.5) {
			t.To = g.target()
		}
	case r < 0.33:
		t.Type = Ignore
	default:
		t.To = g.target()
	}
	switch r := g.rng.Float64(); {
	case r < 0.35:
		t.When = g.guard()
	case r < 0.5:
		t.Else = true
	}
	if t.Type == Ignore {
		return t
	}
	if g.chance(0.3) {
		t.Name = g.id("t")
	}
	t.Do = []gact{g.logAct("do "+t.From+" "+t.On, t.From)}
	if g.chance(0.2) {
		t.Do = append(t.Do, g.raiseAct())
	}
	if g.chance(0.3) {
		t.Emit = []string{"t-effect"}
	}
	return t
}
