package fsm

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

type generator struct {
	rng  *rand.Rand
	spec *gspec
	n    int
	real []string // states that aren't pseudo-states
}

// genSpec makes the random definition for seed.
func genSpec(seed uint64) (*gspec, *gdef) {
	g := &generator{rng: rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15)), spec: &gspec{}}
	if g.chance(0.2) { // a parallel root is legal too
		g.spec.Root = g.parallel("", 0)
	} else {
		g.spec.Root = g.composite("", 0)
	}
	g.choices()
	for range 3 * len(g.real) {
		g.spec.Transitions = append(g.spec.Transitions, g.transition())
		if !validButReach(g.spec) {
			g.spec.Transitions = g.spec.Transitions[:len(g.spec.Transitions)-1]
		}
	}
	// Declare the states out of document order, so the engine's ordering
	// can't lean on the order they were declared in.
	g.rng.Shuffle(len(g.spec.States), func(i, j int) {
		g.spec.States[i], g.spec.States[j] = g.spec.States[j], g.spec.States[i]
	})
	return g.spec, g.markUnused()
}

const (
	errUnreachable = " can't be reached from the initial configuration"
	errReachable   = " is marked Unused but is reachable"
)

// specProblems is each problem Define found, or nil.
func specProblems(spec *gspec) []string {
	_, err := Define(spec)
	if err == nil {
		return nil
	}
	var joined interface{ Unwrap() []error }
	for _, e := range err.(interface{ Unwrap() []error }).Unwrap() {
		if j, ok := e.(interface{ Unwrap() []error }); ok {
			joined = j
		}
	}
	var out []string
	for _, e := range joined.Unwrap() {
		out = append(out, e.Error())
	}
	return out
}

// validButReach reports whether Define's only problems, if any, are about
// reachability, which markUnused settles at the end.
func validButReach(spec *gspec) bool {
	for _, p := range specProblems(spec) {
		if !strings.Contains(p, errUnreachable) && !strings.Contains(p, errReachable) {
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
		in := gact{Name: "in", Fn: func(_ context.Context, c *gctx, _ ev, o gout) {
			c.Balance[id]++
			c.Log = append(c.Log, "in:"+id)
			if o.Exited(id) {
				c.Log = append(c.Log, "reentered:"+id)
			}
		}}
		out := gact{Name: "out", Fn: func(_ context.Context, c *gctx, _ ev, _ gout) {
			c.Balance[id]--
			c.Log = append(c.Log, "out:"+id)
		}}
		s.Entry, s.Exit = []gact{in}, []gact{out}
		if g.chance(0.3) {
			s.Entry = append(s.Entry, gact{Name: "emit", Fn: func(_ context.Context, _ *gctx, _ ev, o gout) { o.Emit("e:" + id) }})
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
	for range 1 + g.rng.IntN(3) {
		kids = append(kids, g.child(id, depth+1))
	}
	g.spec.States[i].Initial = g.pick(kids)
	if g.chance(0.3) {
		h := gstate{ID: g.id("H"), Parent: id, Type: ShallowHistory}
		if g.chance(0.5) {
			h.Type = DeepHistory
		}
		if g.chance(0.5) {
			h.Default = g.pick(kids)
		}
		g.add(h)
	}
	return id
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
			b.Do = []gact{g.logAct("branch " + b.Name)}
		}
		if g.chance(0.3) {
			b.Emit = []string{"branch-effect"}
		}
		out[i] = b
	}
	return out
}

// target is any state but the root: choices and history states included.
func (g *generator) target() string {
	s := g.spec.States[1+g.rng.IntN(len(g.spec.States)-1)]
	return s.ID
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

func (g *generator) logAct(name string) gact {
	return gact{Name: name, Fn: func(_ context.Context, c *gctx, _ ev, o gout) {
		c.Log = append(c.Log, name)
		c.N++
		o.Note(name)
		o.Emit(name)
	}}
}

func (g *generator) transition() gtrans {
	t := gtrans{From: g.pick(g.real), On: g.pick(genKinds)}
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
	case r < 0.45:
		t.Else = true
	}
	if t.Type == Ignore {
		return t
	}
	if g.chance(0.3) {
		t.Name = g.id("t")
	}
	t.Do = []gact{g.logAct("do " + t.From + " " + t.On)}
	if g.chance(0.2) {
		raise := g.pick(genKinds)
		t.Do = append(t.Do, gact{Name: "raise " + raise, Fn: func(_ context.Context, _ *gctx, _ ev, o gout) { o.Raise(ev{kind: raise}) }})
	}
	if g.chance(0.3) {
		t.Emit = []string{"t-effect"}
	}
	return t
}
