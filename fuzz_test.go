package statechart

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/stretchr/testify/require"
)

// The fuzz machine combines what interacts: parallel regions, deep history,
// a choice reading another region, reenter, internal transitions, raised
// events and failed commits.
//
//	Root{Main(parallel){Act{Running{Idle, Busy{Working, Refining}, RH*}, Held, X?},
//	                    Side{s1, s2}}, Off}
type fctx struct {
	Balance map[string]int // entries minus exits, per state
	Ticks   int
}

func (c *fctx) Clone() *fctx {
	return &fctx{Balance: maps.Clone(c.Balance), Ticks: c.Ticks}
}

type (
	fstate = StateSpec[string, ev, *fctx, string]
	fact   = Action[string, ev, *fctx, string]
	fout   = Out[string, ev, string]
	fmach  = Machine[string, string, ev, *fctx, string]
)

func counted(s fstate) fstate {
	if s.Type.pseudo() {
		return s
	}
	s.Entry = []fact{{Name: "in", Fn: func(_ context.Context, c *fctx, _ ev, _ fout) { c.Balance[s.ID]++ }}}
	s.Exit = []fact{{Name: "out", Fn: func(_ context.Context, c *fctx, _ ev, _ fout) { c.Balance[s.ID]-- }}}
	return s
}

func fuzzSpec() *Spec[string, string, ev, *fctx, string] {
	tick := fact{Name: "tick", Fn: func(_ context.Context, c *fctx, _ ev, _ fout) { c.Ticks++ }}
	raise := fact{Name: "raise tick", Fn: func(_ context.Context, _ *fctx, _ ev, o fout) { o.Raise(ev{kind: "tick"}) }}
	inS2 := Guard[string, ev, *fctx]{Name: "in s2", Fn: func(_ *fctx, _ ev, in View[string]) bool { return in.Is("s2") }}
	states := []fstate{
		{ID: "Root", Type: Composite, Initial: "Main"},
		{ID: "Main", Parent: "Root", Type: Parallel},
		{ID: "Act", Parent: "Main", Type: Composite, Initial: "Running"},
		{ID: "Running", Parent: "Act", Type: Composite, Initial: "Idle"},
		{ID: "Idle", Parent: "Running"},
		{ID: "Busy", Parent: "Running", Type: Composite, Initial: "Working"},
		{ID: "Working", Parent: "Busy"},
		{ID: "Refining", Parent: "Busy"},
		{ID: "RH", Parent: "Running", Type: DeepHistory},
		{ID: "Held", Parent: "Act"},
		{ID: "X", Parent: "Act", Type: Choice, Branches: []BranchSpec[string, ev, *fctx, string]{{When: inS2, To: "Working"}, {To: "Idle"}}},
		{ID: "Side", Parent: "Main", Type: Composite, Initial: "s1"},
		{ID: "s1", Parent: "Side"},
		{ID: "s2", Parent: "Side"},
		{ID: "Off", Parent: "Root"},
	}
	for i := range states {
		states[i] = counted(states[i])
	}
	return &Spec[string, string, ev, *fctx, string]{Root: "Root", States: states, Transitions: []TransitionSpec[string, string, ev, *fctx, string]{
		{From: "Idle", On: "work", To: "Busy"},
		{From: "Working", On: "refine", To: "Refining"},
		{From: "Refining", On: "done", To: "Idle", Do: []fact{raise}},
		{From: "Running", On: "limit", To: "Held"},
		{From: "Held", On: "reset", To: "RH"},
		{From: "Held", On: "pick", To: "X"},
		{From: "Running", On: "restart", Type: Reenter, To: "RH"},
		{From: "s1", On: "flip", To: "s2"},
		{From: "s2", On: "flip", To: "s1"},
		{From: "Side", On: "tick", Type: Internal, Do: []fact{tick}},
		{From: "Main", On: "off", To: "Off"},
		{From: "Off", On: "on", To: "Main"},
		{From: "Off", On: "deep", To: "Refining"},
		{From: "Off", On: "tick", Type: Ignore},
	}}
}

var fuzzEvents = []string{"work", "refine", "done", "limit", "reset", "pick", "restart", "flip", "tick", "off", "on", "deep"}

// fuzzRun is one run: the machine, the commits it saw, and the snapshot and
// context the last committed microstep left, for comparing after a failure.
type fuzzRun struct {
	t       *testing.T
	def     *Definition[string, string, ev, *fctx, string]
	m       *fmach
	commits int
	steps   int
	failing bool
}

func (r *fuzzRun) Microstep(*Microstep[string, ev]) { r.steps++ }
func (r *fuzzRun) Dropped(*Drop[string, ev])        {}

func (r *fuzzRun) commit(context.Context, *Commit[string, ev, *fctx]) error {
	if r.failing {
		return errors.New("injected")
	}
	r.commits++
	return nil
}

func FuzzMachine(f *testing.F) {
	f.Add([]byte{0, 1, 3, 4, 7, 8, 2})
	f.Add([]byte{10, 12, 11, 3, 5, 7, 5, 140, 6})
	f.Add([]byte{7, 3, 133, 4, 0, 1, 6, 2, 8, 9})
	f.Add([]byte{9, 11, 7, 3, 4, 9, 10}) // off, then deep into one region of Main
	def, err := Define(fuzzSpec())
	require.NoError(f, err)
	f.Fuzz(func(t *testing.T, input []byte) {
		r := &fuzzRun{t: t, def: def}
		r.m = def.New(&fctx{Balance: map[string]int{}}, &Options[string, ev]{Observer: r})
		r.m.OnCommit(r.commit)
		_, err := r.m.Start(context.Background(), ev{kind: "start"})
		require.NoError(t, err)
		r.check()
		for _, b := range input {
			r.fire(b)
		}
	})
}

// fire sends one event. The high bit makes that microstep's commit fail.
func (r *fuzzRun) fire(b byte) {
	kind := fuzzEvents[int(b&0x7f)%len(fuzzEvents)]
	r.failing = b&0x80 != 0
	before, ctxBefore := r.m.Snapshot(), r.m.Context()
	_, err := r.m.Fire(context.Background(), ev{kind: kind})
	switch {
	case err == nil, errors.Is(err, ErrUnhandled):
	case errors.Is(err, ErrCommit) && r.failing:
		require.Equal(r.t, before, r.m.Snapshot(), "a failed commit changes nothing")
		require.Same(r.t, ctxBefore, r.m.Context())
	default:
		require.NoError(r.t, err, "event %s", kind)
	}
	r.check()
}

// check verifies the invariants after every Fire.
func (r *fuzzRun) check() {
	t, m := r.t, r.m
	snap := m.Snapshot()
	restored, err := r.def.Restore(m.Context().Clone(), snap, nil)
	require.NoError(t, err, "the configuration and history records are legal")
	require.Equal(t, m.Configuration(), restored.Configuration())
	// Through the public API only, so the engine's insides can change under
	// it: Is over every state, pseudo-states included, which are never
	// active.
	for _, s := range r.def.States() {
		require.Equal(t, m.Is(s), restored.Is(s), "every ancestor of an active leaf is active, and nothing else is: %s", s)
		want := 0
		if m.Is(s) {
			want = 1
		}
		require.Equal(t, want, m.Context().Balance[s], "entries and exits balance for %s", s)
	}
	require.Equal(t, r.commits, r.steps, "the observer saw exactly the commits that succeeded")
}
