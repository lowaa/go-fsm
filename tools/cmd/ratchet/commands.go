package main

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/lowaa/go-fsm/tools/internal/coverage"
	"github.com/lowaa/go-fsm/tools/internal/gremlins"
	"github.com/lowaa/go-fsm/tools/internal/ratchet"
)

const (
	modeCheck      = "check"
	modePrune      = "prune"
	modeRebaseline = "rebaseline"
)

func (a *app) coverage(args []string) (int, error) {
	var (
		common   commonFlags
		profiles listFlag
	)
	set := a.newFlagSet("coverage")
	common.register(set)
	set.Var(&profiles, "profile", "cover profile (repeatable)")
	if err := set.Parse(args); err != nil {
		return exitError, err
	}
	if err := common.validate(); err != nil {
		return exitError, err
	}
	if len(profiles) == 0 {
		return exitError, errors.New("at least one --profile is required")
	}
	m, err := coverage.New(&coverage.Options{ModuleDir: common.module, Profiles: profiles})
	if err != nil {
		return exitError, err
	}
	cur, err := m.Measure()
	if err != nil {
		return exitError, err
	}
	return a.execute(&job{
		common:  &common,
		rules:   &ratchet.Rules{Tolerance: 0.1, Floor: 80, HasTotal: true, Absent: m.AbsentPolicy},
		current: cur,
		header:  []string{"# Per-package statement coverage (percent), ratcheted by `ratchet coverage`.", "# A score may rise; a fall of more than 0.1 points fails."},
	})
}

func (a *app) mutation(args []string) (int, error) {
	var (
		common  commonFlags
		reports listFlag
	)
	set := a.newFlagSet("mutation")
	common.register(set)
	set.Var(&reports, "report", "PKG=FILE.json gremlins report (repeatable)")
	if err := set.Parse(args); err != nil {
		return exitError, err
	}
	if err := common.validate(); err != nil {
		return exitError, err
	}
	if len(reports) == 0 {
		return exitError, errors.New("at least one --report is required")
	}
	specs := make([]*gremlins.Spec, 0, len(reports))
	for _, r := range reports {
		s, err := gremlins.ParseSpec(r)
		if err != nil {
			return exitError, err
		}
		specs = append(specs, s)
	}
	res, err := (&gremlins.Loader{ModuleDir: common.module}).Load(specs)
	if err != nil {
		return exitError, err
	}
	a.writeSurvivors(res)
	return a.execute(&job{
		common:    &common,
		rules:     &ratchet.Rules{Tolerance: 2.0, Floor: 80, Absent: res.AbsentPolicy(common.module)},
		current:   res.Scores(),
		keepUnrun: true,
		header:    []string{"# Per-package mutation score (percent), ratcheted by `ratchet mutation`.", "# A score may rise; a fall of more than 2.0 points fails."},
	})
}

func (a *app) writeSurvivors(res *gremlins.Results) {
	for _, name := range res.Unscored() {
		_, _ = fmt.Fprintf(a.stdout, "%s: no decided mutants\n", name)
	}
	_, _ = fmt.Fprintln(a.stdout, "Survivors")
	survivors := res.Survivors()
	if len(survivors) == 0 {
		_, _ = fmt.Fprintln(a.stdout, "  none")
	}
	for _, s := range survivors {
		_, _ = fmt.Fprintf(a.stdout, "  %s\n", s)
	}
	_, _ = fmt.Fprintln(a.stdout)
}

type job struct {
	common    *commonFlags
	rules     *ratchet.Rules
	current   *ratchet.Scores
	keepUnrun bool
	header    []string
}

func (a *app) execute(j *job) (int, error) {
	base, err := ratchet.ReadBaseline(j.common.baseline)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !(missing && j.common.mode == modeRebaseline) {
		if missing {
			return exitError, fmt.Errorf("%w; run with --mode rebaseline to create it", err)
		}
		return exitError, err
	}
	if missing {
		base = ratchet.NewBaseline(j.header)
	}
	if j.common.mode == modeRebaseline {
		return a.rebaseline(j, base)
	}
	return a.compare(j, base)
}

func (a *app) rebaseline(j *job, base *ratchet.Baseline) (int, error) {
	next := &ratchet.Baseline{Header: base.Header, Scores: ratchet.Rebaseline(base.Scores, j.current, j.keepUnrun)}
	if err := next.Write(j.common.baseline); err != nil {
		return exitError, err
	}
	_, _ = fmt.Fprintf(a.stdout, "baseline written to %s\n", j.common.baseline)
	return exitOK, nil
}

func (a *app) compare(j *job, base *ratchet.Baseline) (int, error) {
	res := j.rules.Compare(base.Scores, j.current)
	res.Write(a.stdout)
	if res.Regressed {
		_, _ = fmt.Fprintln(a.stdout, "FAIL: regression")
		return exitRegression, nil
	}
	if j.common.mode == modePrune {
		next := &ratchet.Baseline{Header: base.Header, Scores: res.Next}
		if next.Format() != base.Format() {
			if err := next.Write(j.common.baseline); err != nil {
				return exitError, err
			}
			_, _ = fmt.Fprintf(a.stdout, "baseline tightened: %s\n", j.common.baseline)
		}
	}
	return exitOK, nil
}
