package fsm

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The trace test pins down everything the engine does that anyone can see,
// over generated definitions: the order actions run in, effects, each
// commit's snapshots, transitions, branches and notes, the observer's calls,
// errors, unprocessed events, and the configuration and history after each
// event. A change to the engine that keeps its rules but quietly changes an
// order fails it. It is the reference for making the engine faster: an
// optimisation must reproduce the trace exactly. The run also checks the
// engine's invariants after every event.
//
// go test -run TestTrace -update rewrites the golden file; do that only for
// a change that is meant to change behaviour, and say so.

const (
	traceSeeds  = 60
	traceEvents = 30
	traceFile   = "testdata/trace/generated.txt"
)

const traceAttributes = `# Written by go test -run TestTrace -update (trace_test.go)
* linguist-generated=true
`

func TestTrace(t *testing.T) {
	var sb strings.Builder
	for seed := range uint64(traceSeeds) {
		traceRun(t, &sb, seed, genEvents(seed, traceEvents))
	}
	got := sb.String()
	if *update {
		require.NoError(t, os.MkdirAll(filepath.Dir(traceFile), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(traceFile), ".gitattributes"), []byte(traceAttributes), 0o644))
		require.NoError(t, os.WriteFile(traceFile, []byte(got), 0o644))
	}
	want, err := os.ReadFile(traceFile)
	require.NoError(t, err, "run go test -run TestTrace -update to write it")
	if string(want) == got {
		return
	}
	// The trace is long: name the first line that differs, with the run it's
	// in, rather than printing all of it.
	wl, gl := strings.Split(string(want), "\n"), strings.Split(got, "\n")
	run := ""
	for i := range max(len(wl), len(gl)) {
		w, g := line(wl, i), line(gl, i)
		if strings.HasPrefix(w, "== seed") {
			run = w
		}
		if w != g {
			t.Fatalf("the trace differs at line %d, in %q:\nwant: %s\ngot:  %s", i+1, run, w, g)
		}
	}
}

func line(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return "<end>"
}

// FuzzGenerated runs the invariant checks over generated definitions and
// event sequences.
func FuzzGenerated(f *testing.F) {
	f.Add(uint64(0), []byte{0, 1, 2, 3, 4})
	f.Add(uint64(7), []byte{0x80, 1, 0x82, 3, 4, 9, 10})
	f.Fuzz(func(t *testing.T, seed uint64, input []byte) {
		evs := make([]genEvent, len(input))
		for i, b := range input {
			evs[i] = genEvent{ev: ev{kind: genKinds[int(b&0x7f)%len(genKinds)], n: int(b>>4) % 3}, refuse: b&0x80 != 0}
		}
		var sb strings.Builder
		traceRun(t, &sb, seed%1000, evs)
	})
}

type genEvent struct {
	ev     ev
	refuse bool
}

func genEvents(seed uint64, n int) []genEvent {
	rng := rand.New(rand.NewPCG(seed, 0x2545f4914f6cdd1d))
	out := make([]genEvent, n)
	for i := range out {
		out[i] = genEvent{ev: ev{kind: genKinds[rng.IntN(len(genKinds))], n: rng.IntN(3)}, refuse: rng.Float64() < 0.1}
	}
	return out
}

// tracer is one run's recorder: the commit hook and the observer.
type tracer struct {
	sb     *strings.Builder
	refuse bool
	steps  int // microsteps the observer saw
	saved  int // commits that succeeded
}

func (r *tracer) commit(_ context.Context, c *Commit[string, ev, *gctx]) error {
	if r.refuse {
		fmt.Fprintf(r.sb, "  refused %v\n", c.Transitions)
		return errors.New("refused")
	}
	r.saved++
	fmt.Fprintf(r.sb, "  commit %s -> %s %v\n", snapText(c.From), snapText(c.To), c.Transitions)
	for _, tk := range c.Taken {
		fmt.Fprintf(r.sb, "    taken %q region=%q %q->%q branches=%q\n", tk.Name, tk.Region, tk.From, tk.To, tk.Branches)
	}
	if len(c.Notes) > 0 {
		fmt.Fprintf(r.sb, "    notes %q\n", c.Notes)
	}
	return nil
}

func (r *tracer) Microstep(e ev, transitions []string, _, _ *Snapshot[string]) {
	r.steps++
	fmt.Fprintf(r.sb, "  observed %s/%d %q\n", e.kind, e.n, transitions)
}

func (r *tracer) Dropped(e ev, unhandled bool) {
	fmt.Fprintf(r.sb, "  dropped %s/%d unhandled=%v\n", e.kind, e.n, unhandled)
}

// traceRun runs one generated definition through evs, writing what it sees
// to sb and checking the invariants after every event.
func traceRun(t *testing.T, sb *strings.Builder, seed uint64, evs []genEvent) {
	t.Helper()
	_, def := genSpec(seed)
	fmt.Fprintf(sb, "== seed %d\n%s", seed, def.Describe())
	r := &tracer{sb: sb}
	m := def.New(&gctx{Balance: map[string]int{}}, &Options[string, ev]{Observer: r, MaxChain: 8})
	m.OnCommit(r.commit)
	sb.WriteString("start\n")
	res, err := m.Start(context.Background(), ev{kind: "start"})
	traceResult(sb, res, err, m)
	if err != nil && !m.started {
		return
	}
	checkGenerated(t, def, m, r)
	for _, ge := range evs {
		r.refuse = ge.refuse
		before, ctxBefore := m.Snapshot(), m.Context()
		m.ctx.Log = nil
		fmt.Fprintf(sb, "fire %s/%d", ge.ev.kind, ge.ev.n)
		if ge.refuse {
			sb.WriteString(" (refusing)")
		}
		sb.WriteString("\n")
		res, err := m.Fire(context.Background(), ge.ev)
		traceResult(sb, res, err, m)
		if errors.Is(err, ErrCommit) && len(res.Effects) == 0 && len(res.Unprocessed) > 0 && res.Unprocessed[0] == ge.ev {
			// The fired event's own microstep was refused: nothing changed.
			require.Equal(t, before, m.Snapshot(), "seed %d: a refused commit changes nothing", seed)
			require.Same(t, ctxBefore, m.Context(), "seed %d", seed)
		}
		checkGenerated(t, def, m, r)
	}
}

func traceResult(sb *strings.Builder, res *Result[ev, string], err error, m *gmach) {
	if err != nil {
		fmt.Fprintf(sb, "  error %v\n", err)
	}
	if len(res.Unprocessed) > 0 {
		var un []string
		for _, e := range res.Unprocessed {
			un = append(un, fmt.Sprintf("%s/%d", e.kind, e.n))
		}
		fmt.Fprintf(sb, "  unprocessed %q\n", un)
	}
	if len(res.Effects) > 0 {
		fmt.Fprintf(sb, "  effects %q\n", res.Effects)
	}
	if !m.started {
		return
	}
	if log := m.Context().Log; len(log) > 0 {
		fmt.Fprintf(sb, "  log %q\n", log)
	}
	fmt.Fprintf(sb, "  now %s N=%d\n", snapText(m.Snapshot()), m.Context().N)
}

// snapText prints a snapshot with its history records sorted by composite,
// as the map has no order.
func snapText(s *Snapshot[string]) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%q", s.Leaves)
	for _, p := range slices.Sorted(maps.Keys(s.History)) {
		fmt.Fprintf(&b, " %s=%q", p, s.History[p])
	}
	return b.String()
}

// checkGenerated is the fuzz test's invariants, for a generated definition.
func checkGenerated(t *testing.T, def *gdef, m *gmach, r *tracer) {
	t.Helper()
	snap := m.Snapshot()
	restored, err := def.Restore(m.Context().Clone(), snap, nil)
	require.NoError(t, err, "the configuration and history records are legal")
	require.Equal(t, restored.active, m.active, "every ancestor of an active leaf is active, and nothing else is")
	for i, n := range def.states {
		if n.typ.pseudo() {
			continue
		}
		want := 0
		if m.active[i] {
			want = 1
		}
		require.Equal(t, want, m.Context().Balance[n.id], "entries and exits balance for %s", n.id)
	}
	require.Equal(t, r.saved, r.steps, "the observer saw exactly the commits that succeeded")
}
