package charttest

import (
	"fmt"
	"testing"

	"github.com/lowaa/go-statechart"
	"github.com/stretchr/testify/require"
)

// ringRegions is a parallel state of `regions` regions, each a ring of `size`
// states advanced by its own event "rN": size^regions configurations.
func ringRegions(tb testing.TB, regions, size int) (*tdef, []ev) {
	tb.Helper()
	states := []statechart.StateSpec[string, ev, *tctx, string]{
		{ID: "Root", Type: statechart.Composite, Initial: "P"},
		{ID: "P", Parent: "Root", Type: statechart.Parallel},
	}
	var trs []statechart.TransitionSpec[string, string, ev, *tctx, string]
	var events []ev
	for r := range regions {
		reg := fmt.Sprintf("R%d", r)
		states = append(states, statechart.StateSpec[string, ev, *tctx, string]{ID: reg, Parent: "P", Type: statechart.Composite, Initial: fmt.Sprintf("s%d_0", r)})
		event := fmt.Sprintf("r%d", r)
		events = append(events, ev(event))
		for i := range size {
			id := fmt.Sprintf("s%d_%d", r, i)
			states = append(states, statechart.StateSpec[string, ev, *tctx, string]{ID: id, Parent: reg})
			trs = append(trs, statechart.TransitionSpec[string, string, ev, *tctx, string]{From: id, On: event, To: fmt.Sprintf("s%d_%d", r, (i+1)%size)})
		}
	}
	def, err := statechart.Define(&statechart.Spec[string, string, ev, *tctx, string]{Root: "Root", States: states, Transitions: trs})
	require.NoError(tb, err)
	return def, events
}

func BenchmarkExhaust(b *testing.B) {
	def, events := ringRegions(b, 5, 5)
	b.ReportAllocs()
	for range b.N {
		r := Exhaust(def, &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: events})
		if len(r.Problems) != 0 {
			b.Fatal(r.Problems)
		}
	}
}

func BenchmarkExhaustWorkers(b *testing.B) {
	def, events := ringRegions(b, 5, 5)
	for _, workers := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				Exhaust(def, &Exploration[string, ev, *tctx, string]{NewCtx: newCtx, Start: ev("start"), Events: events, Workers: workers})
			}
		})
	}
}
