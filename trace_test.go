package statechart

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The trace test pins down what the engine does that anyone can see, over
// generated definitions: the order actions run in and what each is given and
// sees, effects, raised events, each commit's snapshots, contexts,
// transitions, branches and notes, the observer's calls, errors, unprocessed
// events, and the configuration and history after each event. A change to the engine that keeps its rules but quietly changes an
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
	moving := 0
	for seed := range uint64(traceSeeds) {
		if traceRun(t, &sb, seed, genEvents(seed, traceEvents)) > 2 { // snapshots
			moving++
		}
	}
	// A change to Define's rules can quietly leave the generator making
	// machines that hardly move; then the trace tests little.
	require.GreaterOrEqual(t, moving, traceSeeds*2/3,
		"too few generated machines reach more than two snapshots: check gen_test.go against Define")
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
	// The trace is long: name the first line that differs, with the run and
	// the event it's in, and write the whole new trace out for a diff.
	gotFile := filepath.Join(t.TempDir(), "generated.txt")
	require.NoError(t, os.WriteFile(gotFile, []byte(got), 0o644))
	wl, gl := strings.Split(string(want), "\n"), strings.Split(got, "\n")
	run, event := "", ""
	for i := range max(len(wl), len(gl)) {
		w, g := line(wl, i), line(gl, i)
		switch {
		case strings.HasPrefix(w, "== seed"):
			run = w
		case strings.HasPrefix(w, "fire "), w == "start":
			event = w
		}
		if w != g {
			t.Fatalf("the trace differs at line %d, in %q, after %q:\nwant: %s\ngot:  %s\n(diff %s %s)",
				i+1, run, event, w, g, traceFile, gotFile)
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
		_ = traceRun(t, &sb, seed%1000, evs)
	})
}

type genEvent struct {
	ev     ev
	refuse bool
}

func genEvents(seed uint64, n int) []genEvent {
	rng := newSeeded(seed, 0x2545f4914f6cdd1d)
	out := make([]genEvent, n)
	for i := range out {
		out[i] = genEvent{ev: ev{kind: genKinds[rng.IntN(len(genKinds))], n: rng.IntN(3)}, refuse: rng.Float64() < 0.1}
	}
	return out
}

// tracer is one run's recorder: the commit hook and the observer.
type tracer struct {
	t      *testing.T
	m      *gmach
	sb     *strings.Builder
	refuse bool
	steps  int // microsteps the observer saw
	saved  int // commits that succeeded
	// from, to and start are the last commit's, which the observer must be
	// given.
	from, to *Snapshot[string]
	start    bool
	// live is the context the machine must hold: the first, then each
	// successful commit's After.
	live *gctx
}

// settled checks, between events, that the machine holds the live context.
func (r *tracer) settled() {
	require.Same(r.t, r.live, r.m.Context(), "the last commit's After is the live context")
}

func (r *tracer) commit(_ context.Context, c *Commit[string, ev, *gctx]) error {
	// Until the commit returns, the machine is as it was.
	require.Same(r.t, r.live, c.Before, "Before is the live context")
	require.NotSame(r.t, c.Before, c.After, "and After its clone")
	require.Equal(r.t, snapText(c.From), snapText(r.m.Snapshot()), "the snapshot is From's until the commit returns")
	if r.refuse {
		fmt.Fprintf(r.sb, "  refused %v\n", takenNames(c.Taken))
		return errors.New("refused")
	}
	r.saved++
	r.from, r.to, r.live, r.start = c.From, c.To, c.After, c.Start
	fmt.Fprintf(r.sb, "  commit %s/%d start=%v %s -> %s %v N=%d->%d\n", c.Event.kind, c.Event.n, c.Start, snapText(c.From), snapText(c.To), takenNames(c.Taken), c.Before.N, c.After.N)
	for _, tk := range c.Taken {
		fmt.Fprintf(r.sb, "    taken %q region=%q %q->%q branches=%q\n", tk.Name, tk.Region, tk.From, tk.To, tk.Branches)
	}
	for _, n := range c.Notes {
		fmt.Fprintf(r.sb, "    note %q region=%q transition=%q taken=%d\n", n.Text, n.Region, n.Transition, n.Taken)
	}
	return nil
}

func (r *tracer) Microstep(m *Microstep[string, ev]) {
	r.steps++
	require.Equal(r.t, r.from, m.From, "the observer gets the commit's snapshot before")
	require.Equal(r.t, r.to, m.To, "and after")
	require.Equal(r.t, r.start, m.Start, "and whether it's Start's")
	fmt.Fprintf(r.sb, "  observed %s/%d %q\n", m.Event.kind, m.Event.n, takenNames(m.Taken))
}

func (r *tracer) Dropped(d *Drop[string, ev]) {
	fmt.Fprintf(r.sb, "  dropped %s/%d unhandled=%v in %s\n", d.Event.kind, d.Event.n, d.Unhandled, snapText(d.In))
}

// traceRun runs one generated definition through evs, writing what it sees
// to sb and checking the invariants after every event. It returns how many
// distinct snapshots, configuration and history, the run passed through.
func traceRun(t *testing.T, sb *strings.Builder, seed uint64, evs []genEvent) int {
	t.Helper()
	spec, def := genSpec(seed)
	fmt.Fprintf(sb, "== seed %d\n", seed)
	printSpec(sb, spec)
	r := &tracer{t: t, sb: sb, live: &gctx{Balance: map[string]int{}}}
	m := def.New(r.live, &Options[string, ev]{Observer: r, MaxChain: 8})
	r.m = m
	m.OnCommit(r.commit)
	ctx := context.WithValue(context.Background(), traceKey{}, true)
	if seed%5 == 2 { // a refused start leaves nothing started, to start again
		r.refuse = true
		sb.WriteString("start (refusing)\n")
		res, err := m.Start(ctx, ev{kind: "start"})
		traceResult(sb, res, err, m)
		require.ErrorIs(t, err, ErrCommit, "seed %d", seed)
		r.settled()
		require.Empty(t, m.Configuration(), "seed %d: a refused start starts nothing", seed)
		_, err = m.Fire(ctx, ev{kind: "a"})
		require.ErrorIs(t, err, ErrNotStarted, "seed %d", seed)
		m.Context().Log = nil
		r.refuse = false
	}
	sb.WriteString("start\n")
	res, err := m.Start(ctx, ev{kind: "start"})
	traceResult(sb, res, err, m)
	checkGenerated(t, def, m, r)
	seen := map[string]bool{snapText(m.Snapshot()): true}
	for _, ge := range evs {
		r.refuse = ge.refuse
		before, ctxBefore := m.Snapshot(), m.Context()
		ctxBefore.Log = nil
		fmt.Fprintf(sb, "fire %s/%d", ge.ev.kind, ge.ev.n)
		if ge.refuse {
			sb.WriteString(" (refusing)")
		}
		fmt.Fprintf(sb, " can=%v\n", m.Can(ge.ev))
		res, err := m.Fire(ctx, ge.ev)
		traceResult(sb, res, err, m)
		if errors.Is(err, ErrCommit) && len(res.Effects) == 0 && len(res.Unprocessed) > 0 && res.Unprocessed[0] == ge.ev {
			// The fired event's own microstep was refused: nothing changed.
			require.Equal(t, before, m.Snapshot(), "seed %d: a refused commit changes nothing", seed)
			require.Same(t, ctxBefore, m.Context(), "seed %d", seed)
		}
		checkGenerated(t, def, m, r)
		seen[snapText(m.Snapshot())] = true
	}
	return len(seen)
}

// printSpec writes the spec in the test's own words, not Describe's, so a
// change to the listing's format leaves the trace as it is.
func printSpec(sb *strings.Builder, spec *gspec) {
	for _, s := range spec.States {
		fmt.Fprintf(sb, "state %s parent=%q %s", s.ID, s.Parent, s.Type)
		if s.Initial != "" {
			fmt.Fprintf(sb, " initial=%s", s.Initial)
		}
		if s.Default != "" {
			fmt.Fprintf(sb, " default=%s", s.Default)
		}
		if s.Unused {
			sb.WriteString(" unused")
		}
		sb.WriteString("\n")
		for _, b := range s.Branches {
			fmt.Fprintf(sb, "  branch %q when=%q -> %s do=%q emit=%q\n", b.Name, b.When.Name, b.To, names(b.Do), b.Emit)
		}
	}
	for _, t := range spec.Transitions {
		fmt.Fprintf(sb, "trans %q %s on %s %s when=%q else=%v -> %q do=%q emit=%q\n",
			t.Name, t.From, t.On, t.Type, t.When.Name, t.Else, t.To, names(t.Do), t.Emit)
	}
}

func names(actions []gact) []string {
	out := make([]string, len(actions))
	for i, a := range actions {
		out[i] = a.Name
	}
	return out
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

// checkGenerated is the fuzz test's invariants, for a generated definition,
// through the public API only, so the engine's insides can change under it.
func checkGenerated(t *testing.T, def *gdef, m *gmach, r *tracer) {
	t.Helper()
	snap := m.Snapshot()
	restored, err := def.Restore(m.Context().Clone(), snap, nil)
	require.NoError(t, err, "the configuration and history records are legal")
	require.Equal(t, snap, restored.Snapshot(), "and restore to themselves")
	require.Equal(t, m.Configuration(), restored.Configuration())
	for _, s := range def.States() {
		require.Equal(t, m.Is(s), restored.Is(s), "every ancestor of an active leaf is active, and nothing else is: %s", s)
		want := 0
		if m.Is(s) {
			want = 1
		}
		require.Equal(t, want, m.Context().Balance[s], "entries and exits balance for %s", s)
	}
	require.Equal(t, r.saved, r.steps, "the observer saw exactly the commits that succeeded")
	r.settled()
}
