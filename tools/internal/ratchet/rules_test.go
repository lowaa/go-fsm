package ratchet

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pkgs(m map[string]float64) *Scores {
	s := NewScores()
	s.Packages = m
	return s
}

func withTotal(s *Scores, v float64) *Scores {
	s.SetTotal(v)
	return s
}

func verdicts(res *Result) map[string]Verdict {
	out := map[string]Verdict{}
	for _, l := range res.Lines {
		out[l.Name] = l.Verdict
	}
	return out
}

func TestCompareVerdicts(t *testing.T) {
	rules := &Rules{Tolerance: 0.1, Floor: 80}
	tests := []struct {
		name      string
		base, cur float64
		want      Verdict
		regressed bool
	}{
		{"improved", 80, 85, Improved, false},
		{"equal", 80, 80, OK, false},
		{"within tolerance", 80, 79.9, OK, false},
		{"just past tolerance", 80, 79.8, Regressed, true},
		{"rounding makes it within", 80, 79.94, OK, false},
		{"rounding makes it past", 80, 79.84, Regressed, true},
		{"tiny rise rounds to equal", 80, 80.04, OK, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := rules.Compare(pkgs(map[string]float64{".": tt.base}), pkgs(map[string]float64{".": tt.cur}))
			assert.Equal(t, tt.want, verdicts(res)["."])
			assert.Equal(t, tt.regressed, res.Regressed)
		})
	}
}

func TestMutationToleranceBoundary(t *testing.T) {
	rules := &Rules{Tolerance: 2.0, Floor: 80}
	base := pkgs(map[string]float64{".": 90})
	assert.False(t, rules.Compare(base, pkgs(map[string]float64{".": 88})).Regressed)
	assert.True(t, rules.Compare(base, pkgs(map[string]float64{".": 87.9})).Regressed)
}

func TestCompareNewPackages(t *testing.T) {
	rules := &Rules{Tolerance: 0.1, Floor: 80}
	base := pkgs(map[string]float64{})
	cur := pkgs(map[string]float64{"./over": 80, "./under": 79.9})
	res := rules.Compare(base, cur)
	assert.Equal(t, New, verdicts(res)["./over"])
	assert.Equal(t, NewUnderFloor, verdicts(res)["./under"])
	assert.True(t, res.Regressed)
	assert.Contains(t, res.Next.Packages, "./over")
	assert.NotContains(t, res.Next.Packages, "./under")
}

func TestCompareAbsent(t *testing.T) {
	base := pkgs(map[string]float64{"./gone": 90, "./partial": 90, "./skipped": 90})
	policy := map[string]AbsentPolicy{"./gone": AbsentStale, "./partial": AbsentRegression}
	tests := []struct {
		name      string
		absent    func(string) AbsentPolicy
		pkg       string
		want      Verdict
		regressed bool
	}{
		{"stale", func(p string) AbsentPolicy { return policy[p] }, "./gone", Stale, false},
		{"has source", func(p string) AbsentPolicy { return policy[p] }, "./partial", Regressed, true},
		{"ignored when no policy", nil, "./skipped", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			only := pkgs(map[string]float64{tt.pkg: 90})
			rules := &Rules{Tolerance: 0.1, Floor: 80, Absent: tt.absent}
			res := rules.Compare(only, pkgs(map[string]float64{}))
			assert.Equal(t, tt.want, verdicts(res)[tt.pkg])
			assert.Equal(t, tt.regressed, res.Regressed)
		})
	}
	// Ignored entries stay in the tightened baseline; stale ones go.
	rules := &Rules{Tolerance: 0.1, Floor: 80, Absent: func(p string) AbsentPolicy {
		if p == "./gone" {
			return AbsentStale
		}
		return AbsentIgnore
	}}
	res := rules.Compare(base, pkgs(map[string]float64{}))
	assert.NotContains(t, res.Next.Packages, "./gone")
	assert.Contains(t, res.Next.Packages, "./skipped")
}

func TestCompareTotal(t *testing.T) {
	rules := &Rules{Tolerance: 0.1, Floor: 80, HasTotal: true}
	base := withTotal(pkgs(map[string]float64{".": 90}), 90)

	res := rules.Compare(base, withTotal(pkgs(map[string]float64{".": 90}), 89.8))
	assert.Equal(t, Regressed, verdicts(res)["total"])
	assert.True(t, res.Regressed)

	res = rules.Compare(base, withTotal(pkgs(map[string]float64{".": 90}), 95))
	assert.Equal(t, Improved, verdicts(res)["total"])
	assert.InDelta(t, 95, *res.Next.Total, 0.001)

	res = rules.Compare(base, pkgs(map[string]float64{}))
	assert.Equal(t, Stale, verdicts(res)["total"])
	assert.False(t, res.Regressed)
	assert.Nil(t, res.Next.Total)
	require.NotNil(t, base.Total, "input must not be mutated")

	noTotal := &Rules{Tolerance: 0.1, Floor: 80}
	res = noTotal.Compare(base, withTotal(pkgs(map[string]float64{".": 90}), 10))
	assert.NotContains(t, verdicts(res), "total")
}

func TestPruneNeverLowers(t *testing.T) {
	rules := &Rules{Tolerance: 0.1, Floor: 80}
	base := pkgs(map[string]float64{"./up": 80, "./within": 90, "./same": 85})
	cur := pkgs(map[string]float64{"./up": 91.26, "./within": 89.9, "./same": 85, "./new": 82})
	res := rules.Compare(base, cur)
	require.False(t, res.Regressed)
	assert.Equal(t, map[string]float64{"./up": 91.3, "./within": 90, "./same": 85, "./new": 82}, res.Next.Packages)
	assert.Equal(t, 80.0, base.Packages["./up"], "input must not be mutated")
}

func TestRebaseline(t *testing.T) {
	base := pkgs(map[string]float64{"./a": 90, "./notrun": 70})
	cur := pkgs(map[string]float64{"./a": 40.04, "./b": 10})

	kept := Rebaseline(base, cur, true)
	assert.Equal(t, map[string]float64{"./a": 40, "./b": 10, "./notrun": 70}, kept.Packages)

	replaced := Rebaseline(withTotal(base, 1), withTotal(cur, 33.33), false)
	assert.Equal(t, map[string]float64{"./a": 40, "./b": 10}, replaced.Packages)
	assert.InDelta(t, 33.3, *replaced.Total, 0.001)
}

func TestResultWrite(t *testing.T) {
	rules := &Rules{Tolerance: 0.1, Floor: 80}
	res := rules.Compare(pkgs(map[string]float64{"./a": 90}), pkgs(map[string]float64{"./a": 85, "./b": 50}))
	var buf bytes.Buffer
	res.Write(&buf)
	assert.Regexp(t, `\./a\s+90\.0\s+85\.0\s+REGRESSED`, buf.String())
	assert.Regexp(t, `\./b\s+-\s+50\.0\s+NEW \(under floor\)`, buf.String())
}
