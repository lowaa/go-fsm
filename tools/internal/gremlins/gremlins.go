// Package gremlins reads gremlins JSON reports into mutation scores.
package gremlins

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/lowaa/go-fsm/tools/internal/gosrc"
	"github.com/lowaa/go-fsm/tools/internal/ratchet"
)

type Counts struct {
	Killed, Lived, TimedOut, NotCovered, NotViable int
}

// Score leaves out NOT COVERED and NOT VIABLE; ok is false when nothing was
// decided.
func (c *Counts) Score() (float64, bool) {
	decided := c.Killed + c.Lived + c.TimedOut
	if decided == 0 {
		return 0, false
	}
	return 100 * float64(c.Killed+c.TimedOut) / float64(decided), true
}

type Survivor struct {
	File         string
	Line, Column int
	Type         string
}

func (s *Survivor) String() string {
	return fmt.Sprintf("%s:%d:%d %s", s.File, s.Line, s.Column, s.Type)
}

type Package struct {
	Name      string
	Counts    Counts
	Survivors []*Survivor
}

type Spec struct {
	Package string
	Path    string
}

// ParseSpec reads a PKG=FILE.json flag value.
func ParseSpec(s string) (*Spec, error) {
	pkg, file, ok := strings.Cut(s, "=")
	if !ok || pkg == "" || file == "" {
		return nil, fmt.Errorf("report %q: want PKG=FILE.json", s)
	}
	return &Spec{Package: pkg, Path: file}, nil
}

type Results struct {
	Packages map[string]*Package
}

type report struct {
	Files []struct {
		FileName  string `json:"file_name"`
		Mutations []struct {
			Type   string `json:"type"`
			Status string `json:"status"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		} `json:"mutations"`
	} `json:"files"`
}

type Loader struct {
	ModuleDir string
}

func (l *Loader) Load(specs []*Spec) (*Results, error) {
	res := &Results{Packages: map[string]*Package{}}
	for _, s := range specs {
		name, err := l.packageName(s.Package)
		if err != nil {
			return nil, err
		}
		pkg := res.Packages[name]
		if pkg == nil {
			pkg = &Package{Name: name}
			res.Packages[name] = pkg
		}
		if err := l.readReport(s.Path, pkg); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// packageName normalises PKG to "." or "./dir" and insists it is a directory
// inside the module.
func (l *Loader) packageName(p string) (string, error) {
	clean := path.Clean(strings.TrimPrefix(p, "./"))
	if clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return "", fmt.Errorf("package %q is outside the module", p)
	}
	if info, err := os.Stat(filepath.Join(l.ModuleDir, filepath.FromSlash(clean))); err != nil || !info.IsDir() {
		return "", fmt.Errorf("package %q is not a directory in the module", p)
	}
	if clean == "." {
		return ".", nil
	}
	return "./" + clean, nil
}

func (l *Loader) readReport(file string, pkg *Package) error {
	data, err := os.ReadFile(file) // #nosec G304 -- path is supplied by the user on the command line
	if err != nil {
		return fmt.Errorf("report: %w", err)
	}
	var rep report
	if err := json.Unmarshal(data, &rep); err != nil {
		return fmt.Errorf("report %s: %w", file, err)
	}
	dir := strings.TrimPrefix(pkg.Name, "./")
	for _, f := range rep.Files {
		for _, m := range f.Mutations {
			s := &Survivor{File: path.Join(dir, f.FileName), Line: m.Line, Column: m.Column, Type: m.Type}
			if err := pkg.record(m.Status, s); err != nil {
				return fmt.Errorf("report %s: %w", file, err)
			}
		}
	}
	return nil
}

func (p *Package) record(status string, s *Survivor) error {
	switch status {
	case "KILLED":
		p.Counts.Killed++
	case "LIVED":
		p.Counts.Lived++
		p.Survivors = append(p.Survivors, s)
	case "TIMED OUT":
		p.Counts.TimedOut++
	case "NOT COVERED":
		p.Counts.NotCovered++
	case "NOT VIABLE":
		p.Counts.NotViable++
	default:
		return fmt.Errorf("unknown mutation status %q", status)
	}
	return nil
}

// Scores holds only packages with decided mutants.
func (r *Results) Scores() *ratchet.Scores {
	s := ratchet.NewScores()
	for name, p := range r.Packages {
		if v, ok := p.Counts.Score(); ok {
			s.Packages[name] = v
		}
	}
	return s
}

// AbsentPolicy returns the rule for baseline packages without a score. A
// package that was run but has none had nothing decided, so its tests have
// stopped catching anything; one not run is only stale once its source is
// gone, which keeps a run of a subset fine.
func (r *Results) AbsentPolicy(moduleDir string) func(pkg string) ratchet.AbsentPolicy {
	return func(pkg string) ratchet.AbsentPolicy {
		if _, ran := r.Packages[pkg]; ran {
			return ratchet.AbsentRegression
		}
		if !gosrc.HasSource(moduleDir, pkg) {
			return ratchet.AbsentStale
		}
		return ratchet.AbsentIgnore
	}
}

func (r *Results) Unscored() []string {
	var names []string
	for name, p := range r.Packages {
		if _, ok := p.Counts.Score(); !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (r *Results) Survivors() []*Survivor {
	var all []*Survivor
	for _, p := range r.Packages {
		all = append(all, p.Survivors...)
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})
	return all
}
