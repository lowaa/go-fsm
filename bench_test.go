package statechart

import (
	"context"
	"testing"
)

// The benchmarks use the fuzz machine: two parallel regions, deep history, a
// choice reading another region, Reenter and raised events, so each Fire
// does a representative amount of work.

func BenchmarkDefine(b *testing.B) {
	spec := fuzzSpec()
	for b.Loop() {
		if _, err := Define(spec); err != nil {
			b.Fatal(err)
		}
	}
}

// fuzzRound is a cycle of events that returns the fuzz machine to where it
// started, through history, a choice, raised events and a parallel exit.
var fuzzRound = []string{"work", "refine", "limit", "reset", "done", "flip", "tick", "off", "on"}

func benchmarkFire(b *testing.B, commit bool) {
	def, err := Define(fuzzSpec())
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	m := def.New(&fctx{Balance: map[string]int{}}, nil)
	if commit {
		m.OnCommit(func(context.Context, *Commit[string, ev, *fctx]) error { return nil })
	}
	if _, err := m.Start(ctx, ev{kind: "start"}); err != nil {
		b.Fatal(err)
	}
	i := 0
	for b.Loop() {
		if _, err := m.Fire(ctx, ev{kind: fuzzRound[i%len(fuzzRound)]}); err != nil {
			b.Fatal(err)
		}
		i++
	}
}

func BenchmarkFire(b *testing.B)           { benchmarkFire(b, false) }
func BenchmarkFireWithCommit(b *testing.B) { benchmarkFire(b, true) }
