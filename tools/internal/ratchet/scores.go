// Package ratchet holds the baseline file format and the rules that compare
// current scores against it.
package ratchet

import (
	"maps"
	"math"
)

const totalName = "total"

// Scores are percentages per package, plus an optional overall total.
type Scores struct {
	Packages map[string]float64
	Total    *float64
}

func NewScores() *Scores {
	return &Scores{Packages: map[string]float64{}}
}

func (s *Scores) Clone() *Scores {
	c := &Scores{Packages: maps.Clone(s.Packages)}
	if c.Packages == nil {
		c.Packages = map[string]float64{}
	}
	if s.Total != nil {
		t := *s.Total
		c.Total = &t
	}
	return c
}

func (s *Scores) SetTotal(v float64) {
	s.Total = &v
}

// Round1 rounds to the one decimal the baseline file stores, so that every
// comparison is made on values a reader can see.
func Round1(v float64) float64 {
	return math.Round(v*10) / 10
}

// tenths converts to integer tenths of a point, avoiding float comparison
// artefacts such as 87.5-87.4 > 0.1.
func tenths(v float64) int {
	return int(math.Round(v * 10))
}

// Rebaseline returns the scores to write for a rebaseline. With keepUnrun,
// baseline entries for packages missing from this run survive, which is what
// lets a mutation run of a subset refresh only its own packages.
func Rebaseline(base, cur *Scores, keepUnrun bool) *Scores {
	next := NewScores()
	if keepUnrun {
		next = base.Clone()
	}
	for name, v := range cur.Packages {
		next.Packages[name] = Round1(v)
	}
	if cur.Total != nil {
		next.SetTotal(Round1(*cur.Total))
	}
	return next
}
