package statechart

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// The test machines use strings for states, kinds and effects, so specs read
// like the diagrams they stand for.

type ev struct {
	kind string
	n    int
}

func (e ev) Kind() string { return e.kind }

type tctx struct {
	Log []string
	N   int
}

func (c *tctx) Clone() *tctx {
	d := *c
	d.Log = slices.Clone(c.Log)
	return &d
}

type (
	tspec  = Spec[string, string, ev, *tctx, string]
	tstate = StateSpec[string, ev, *tctx, string]
	ttrans = TransitionSpec[string, string, ev, *tctx, string]
	tdef   = Definition[string, string, ev, *tctx, string]
	tmach  = Machine[string, string, ev, *tctx, string]
	tguard = Guard[string, ev, *tctx]
	tact   = Action[string, ev, *tctx, string]
	tout   = Out[string, ev, string]
)

func leaf(id, parent string) tstate { return tstate{ID: id, Parent: parent} }

func comp(id, parent, initial string) tstate {
	return tstate{ID: id, Parent: parent, Type: Composite, Initial: initial}
}

func par(id, parent string) tstate { return tstate{ID: id, Parent: parent, Type: Parallel} }

// logged gives a state entry and exit actions that log "entry:<id>" and
// "exit:<id>".
func logged(s tstate) tstate {
	s.Entry = []tact{logAct("entry:" + s.ID)}
	s.Exit = []tact{logAct("exit:" + s.ID)}
	return s
}

func logAct(name string) tact {
	return tact{Name: name, Fn: func(_ context.Context, c *tctx, _ ev, _ tout) { c.Log = append(c.Log, name) }}
}

func emitAct(f string) tact {
	return tact{Name: "emit " + f, Fn: func(_ context.Context, _ *tctx, _ ev, o tout) { o.Emit(f) }}
}

func raiseAct(kind string) tact {
	return tact{Name: "raise " + kind, Fn: func(_ context.Context, _ *tctx, _ ev, o tout) { o.Raise(ev{kind: kind}) }}
}

func incAct() tact {
	return tact{Name: "inc", Fn: func(_ context.Context, c *tctx, _ ev, _ tout) { c.N++ }}
}

// when passes if the event's n equals want.
func when(want int) tguard {
	return tguard{Name: "n is " + string(rune('0'+want)), Fn: func(_ *tctx, e ev, _ View[string]) bool { return e.n == want }}
}

func ctxIs(want int) tguard {
	return tguard{Name: "N is set", Fn: func(c *tctx, _ ev, _ View[string]) bool { return c.N == want }}
}

func inState(s string) tguard {
	return tguard{Name: "in " + s, Fn: func(_ *tctx, _ ev, in View[string]) bool { return in.Is(s) }}
}

func define(t *testing.T, spec *tspec) *tdef {
	t.Helper()
	def, err := Define(spec)
	require.NoError(t, err)
	return def
}

// start defines spec and starts a machine on a fresh context.
func start(t *testing.T, spec *tspec) *tmach {
	t.Helper()
	m := define(t, spec).New(&tctx{}, nil)
	_, err := m.Start(context.Background(), ev{kind: "start"})
	require.NoError(t, err)
	return m
}

func fire(t *testing.T, m *tmach, kind string) *Result[ev, string] {
	t.Helper()
	res, err := m.Fire(context.Background(), ev{kind: kind})
	require.NoError(t, err)
	return res
}

// clearLog empties the log between steps, so each assertion is about one.
func clearLog(m *tmach) { m.ctx.Log = nil }
