// Package coverage turns Go cover profiles into per-package scores.
package coverage

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/cover"

	"github.com/lowaa/go-fsm/tools/internal/gosrc"
	"github.com/lowaa/go-fsm/tools/internal/ratchet"
)

var generatedRe = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

type Options struct {
	ModuleDir string
	Profiles  []string
}

type Measurer struct {
	opts       *Options
	modulePath string
	generated  map[string]bool
}

type blockKey struct {
	file                                 string
	startLine, startCol, endLine, endCol int
}

type blockVal struct {
	stmts   int
	covered bool
}

type tally struct{ stmts, covered int }

func (t *tally) add(v blockVal) {
	t.stmts += v.stmts
	if v.covered {
		t.covered += v.stmts
	}
}

func (t *tally) percent() float64 {
	return 100 * float64(t.covered) / float64(t.stmts)
}

func New(opts *Options) (*Measurer, error) {
	data, err := os.ReadFile(filepath.Join(opts.ModuleDir, "go.mod")) // #nosec G304 -- directory is supplied by the user on the command line
	if err != nil {
		return nil, fmt.Errorf("read go.mod: %w", err)
	}
	mod := modfile.ModulePath(data)
	if mod == "" {
		return nil, fmt.Errorf("no module path in %s/go.mod", opts.ModuleDir)
	}
	return &Measurer{opts: opts, modulePath: mod, generated: map[string]bool{}}, nil
}

// Measure merges the profiles and scores every included package.
func (m *Measurer) Measure() (*ratchet.Scores, error) {
	blocks, err := m.merge()
	if err != nil {
		return nil, err
	}
	pkgs := map[string]*tally{}
	total := &tally{}
	for key, val := range blocks {
		pkg, include, err := m.include(key.file)
		if err != nil {
			return nil, err
		}
		if !include {
			continue
		}
		if pkgs[pkg] == nil {
			pkgs[pkg] = &tally{}
		}
		pkgs[pkg].add(val)
		total.add(val)
	}
	scores := ratchet.NewScores()
	for name, t := range pkgs {
		if t.stmts > 0 {
			scores.Packages[name] = t.percent()
		}
	}
	if total.stmts > 0 {
		scores.SetTotal(total.percent())
	}
	return scores, nil
}

// merge unions the profiles: a block counts as covered if any profile
// covers it.
func (m *Measurer) merge() (map[blockKey]blockVal, error) {
	blocks := map[blockKey]blockVal{}
	for _, p := range m.opts.Profiles {
		profiles, err := cover.ParseProfiles(p)
		if err != nil {
			return nil, fmt.Errorf("profile %s: %w", p, err)
		}
		for _, prof := range profiles {
			for _, b := range prof.Blocks {
				key := blockKey{prof.FileName, b.StartLine, b.StartCol, b.EndLine, b.EndCol}
				v := blocks[key]
				v.stmts = b.NumStmt
				v.covered = v.covered || b.Count > 0
				blocks[key] = v
			}
		}
	}
	return blocks, nil
}

// include maps an import-path file name to its package and reports whether
// it counts towards the score.
func (m *Measurer) include(file string) (string, bool, error) {
	rel, ok := strings.CutPrefix(file, m.modulePath+"/")
	if !ok {
		return "", false, fmt.Errorf("%s is outside module %s", file, m.modulePath)
	}
	pkg := packageName(path.Dir(rel))
	gen, err := m.isGenerated(rel)
	if err != nil {
		return "", false, err
	}
	return pkg, !gen, nil
}

func packageName(dir string) string {
	if dir == "." {
		return "."
	}
	return "./" + dir
}

func (m *Measurer) isGenerated(rel string) (bool, error) {
	if g, ok := m.generated[rel]; ok {
		return g, nil
	}
	data, err := os.ReadFile(filepath.Join(m.opts.ModuleDir, filepath.FromSlash(rel))) // #nosec G304 -- directory is supplied by the user on the command line
	if err != nil {
		return false, fmt.Errorf("read source: %w", err)
	}
	g := hasGeneratedHeader(string(data))
	m.generated[rel] = g
	return g, nil
}

func hasGeneratedHeader(src string) bool {
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimRight(line, "\r")
		if generatedRe.MatchString(line) {
			return true
		}
		if strings.HasPrefix(line, "package ") {
			return false
		}
	}
	return false
}

// AbsentPolicy says a baseline package with source left but no profile data
// means the measurement is partial; one without source was removed.
func (m *Measurer) AbsentPolicy(pkg string) ratchet.AbsentPolicy {
	if gosrc.HasSource(m.opts.ModuleDir, pkg) {
		return ratchet.AbsentRegression
	}
	return ratchet.AbsentStale
}
