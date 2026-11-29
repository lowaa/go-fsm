package ratchet

import (
	"fmt"
	"io"
	"sort"
)

type Verdict string

const (
	OK            Verdict = "ok"
	Improved      Verdict = "improved"
	Regressed     Verdict = "REGRESSED"
	New           Verdict = "NEW"
	NewUnderFloor Verdict = "NEW (under floor)"
	Stale         Verdict = "stale"
)

// AbsentPolicy says what a baseline package missing from the current
// measurement means.
type AbsentPolicy int

const (
	// AbsentIgnore leaves the entry alone, e.g. a mutation run of a subset.
	AbsentIgnore AbsentPolicy = iota
	// AbsentStale notes the entry and drops it on prune.
	AbsentStale
	// AbsentRegression fails: the measurement is partial.
	AbsentRegression
)

// Rules is one ratchet's configuration.
type Rules struct {
	Tolerance float64
	Floor     float64
	HasTotal  bool
	// Absent decides for baseline packages missing from the current scores;
	// nil means AbsentIgnore.
	Absent func(pkg string) AbsentPolicy
}

type Line struct {
	Name     string
	Baseline *float64
	Current  *float64
	Verdict  Verdict
}

type Result struct {
	Lines     []*Line
	Regressed bool
	// Next is the tightened baseline for prune; never lower than the input.
	Next *Scores
}

func (r *Rules) Compare(base, cur *Scores) *Result {
	res := &Result{Next: base.Clone()}
	for name, v := range cur.Packages {
		r.comparePackage(res, name, base, v)
	}
	for name := range base.Packages {
		if _, ok := cur.Packages[name]; !ok {
			r.absent(res, name, base.Packages[name])
		}
	}
	sort.Slice(res.Lines, func(i, j int) bool { return res.Lines[i].Name < res.Lines[j].Name })
	if r.HasTotal {
		r.compareTotal(res, base, cur)
	}
	return res
}

func (r *Rules) judge(base, cur float64) Verdict {
	b, c := tenths(base), tenths(cur)
	switch {
	case c > b:
		return Improved
	case b-c > tenths(r.Tolerance):
		return Regressed
	default:
		return OK
	}
}

func (r *Rules) comparePackage(res *Result, name string, base *Scores, cur float64) {
	b, ok := base.Packages[name]
	if !ok {
		r.newPackage(res, name, cur)
		return
	}
	v := r.judge(b, cur)
	res.add(name, &b, &cur, v)
	if v == Improved {
		res.Next.Packages[name] = Round1(cur)
	}
}

func (r *Rules) newPackage(res *Result, name string, cur float64) {
	if tenths(cur) < tenths(r.Floor) {
		res.add(name, nil, &cur, NewUnderFloor)
		return
	}
	res.add(name, nil, &cur, New)
	res.Next.Packages[name] = Round1(cur)
}

func (r *Rules) absent(res *Result, name string, base float64) {
	policy := AbsentIgnore
	if r.Absent != nil {
		policy = r.Absent(name)
	}
	switch policy {
	case AbsentStale:
		res.add(name, &base, nil, Stale)
		delete(res.Next.Packages, name)
	case AbsentRegression:
		res.add(name, &base, nil, Regressed)
	case AbsentIgnore:
	}
}

func (r *Rules) compareTotal(res *Result, base, cur *Scores) {
	if cur.Total == nil {
		if base.Total != nil {
			res.add(totalName, base.Total, nil, Stale)
			res.Next.Total = nil
		}
		return
	}
	if base.Total == nil {
		res.add(totalName, nil, cur.Total, New)
		res.Next.SetTotal(Round1(*cur.Total))
		return
	}
	v := r.judge(*base.Total, *cur.Total)
	res.add(totalName, base.Total, cur.Total, v)
	if v == Improved {
		res.Next.SetTotal(Round1(*cur.Total))
	}
}

func (res *Result) add(name string, base, cur *float64, v Verdict) {
	res.Lines = append(res.Lines, &Line{Name: name, Baseline: base, Current: cur, Verdict: v})
	if v == Regressed || v == NewUnderFloor {
		res.Regressed = true
	}
}

func fmtScore(v *float64) string {
	if v == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f", *v)
}

func (res *Result) Write(w io.Writer) {
	width := len("package")
	for _, l := range res.Lines {
		width = max(width, len(l.Name))
	}
	_, _ = fmt.Fprintf(w, "%-*s  %8s  %8s  %s\n", width, "package", "baseline", "current", "verdict")
	for _, l := range res.Lines {
		_, _ = fmt.Fprintf(w, "%-*s  %8s  %8s  %s\n", width, l.Name, fmtScore(l.Baseline), fmtScore(l.Current), l.Verdict)
	}
}
