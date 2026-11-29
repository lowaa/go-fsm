package gremlins

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-fsm/tools/internal/ratchet"
)

func mut(typ, status string, line, col int) string {
	return `{"type":"` + typ + `","status":"` + status + `","line":` + itoa(line) + `,"column":` + itoa(col) + `}`
}

func itoa(n int) string {
	return strconv.Itoa(n)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func TestLoadScoresAndSurvivors(t *testing.T) {
	mod := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(mod, "internal", "x"), 0o750))
	root := filepath.Join(mod, "root.json")
	writeFile(t, root, `{"files":[{"file_name":"fsm.go","mutations":[`+
		mut("CONDITIONALS_BOUNDARY", "KILLED", 12, 7)+","+
		mut("CONDITIONALS_NEGATION", "TIMED OUT", 13, 1)+","+
		mut("ARITHMETIC_BASE", "LIVED", 20, 3)+","+
		mut("ARITHMETIC_BASE", "NOT COVERED", 30, 3)+","+
		mut("ARITHMETIC_BASE", "NOT VIABLE", 31, 3)+`]}]}`)
	sub := filepath.Join(mod, "sub.json")
	writeFile(t, sub, `{"files":[{"file_name":"a.go","mutations":[`+mut("X", "LIVED", 2, 4)+`]},{"file_name":"b.go","mutations":[`+mut("Y", "KILLED", 1, 1)+`]}]}`)
	empty := filepath.Join(mod, "empty.json")
	writeFile(t, empty, `{"files":[{"file_name":"c.go","mutations":[`+mut("X", "NOT COVERED", 2, 4)+`]}]}`)

	l := &Loader{ModuleDir: mod}
	res, err := l.Load([]*Spec{{"internal/x", sub}, {".", root}, {"./", empty}})
	require.NoError(t, err)

	scores := res.Scores()
	assert.InDelta(t, 66.667, scores.Packages["."], 0.001, "(killed+timeout)/(killed+lived+timeout)")
	assert.InDelta(t, 50, scores.Packages["./internal/x"], 0.001)
	assert.Equal(t, 2, res.Packages["."].Counts.NotCovered, "reports for one package merge")

	var got []string
	for _, s := range res.Survivors() {
		got = append(got, s.String())
	}
	assert.Equal(t, []string{"fsm.go:20:3 ARITHMETIC_BASE", "internal/x/a.go:2:4 X"}, got)
}

func TestNotViableIsNotScored(t *testing.T) {
	mod := t.TempDir()
	r := filepath.Join(mod, "r.json")
	writeFile(t, r, `{"files":[{"file_name":"c.go","mutations":[`+
		mut("X", "KILLED", 1, 1)+","+mut("X", "NOT VIABLE", 2, 1)+","+mut("X", "NOT VIABLE", 3, 1)+`]}]}`)
	res, err := (&Loader{ModuleDir: mod}).Load([]*Spec{{".", r}})
	require.NoError(t, err)
	assert.InDelta(t, 100, res.Scores().Packages["."], 0.001)

	onlyNotViable := filepath.Join(mod, "nv.json")
	writeFile(t, onlyNotViable, `{"files":[{"file_name":"c.go","mutations":[`+mut("X", "NOT VIABLE", 1, 1)+`]}]}`)
	res, err = (&Loader{ModuleDir: mod}).Load([]*Spec{{".", onlyNotViable}})
	require.NoError(t, err)
	assert.Empty(t, res.Scores().Packages)
}

func TestAbsentPolicy(t *testing.T) {
	mod := t.TempDir()
	writeFile(t, filepath.Join(mod, "run", "r.go"), "package r\n")
	writeFile(t, filepath.Join(mod, "kept", "k.go"), "package k\n")
	writeFile(t, filepath.Join(mod, "testsonly", "a_test.go"), "package a\n")
	rep := filepath.Join(mod, "r.json")
	writeFile(t, rep, `{"files":[{"file_name":"r.go","mutations":[`+mut("X", "NOT COVERED", 1, 1)+`]}]}`)
	res, err := (&Loader{ModuleDir: mod}).Load([]*Spec{{"./run", rep}})
	require.NoError(t, err)

	policy := res.AbsentPolicy(mod)
	assert.Equal(t, ratchet.AbsentRegression, policy("./run"), "run but nothing decided")
	assert.Equal(t, ratchet.AbsentIgnore, policy("./kept"), "not run, source remains")
	assert.Equal(t, ratchet.AbsentStale, policy("./deleted"))
	assert.Equal(t, ratchet.AbsentStale, policy("./testsonly"))
}

func TestUnscoredPackage(t *testing.T) {
	mod := t.TempDir()
	r := filepath.Join(mod, "r.json")
	writeFile(t, r, `{"files":[{"file_name":"c.go","mutations":[`+mut("X", "NOT COVERED", 2, 4)+`]}]}`)
	res, err := (&Loader{ModuleDir: mod}).Load([]*Spec{{".", r}})
	require.NoError(t, err)
	assert.Empty(t, res.Scores().Packages)
	assert.Equal(t, []string{"."}, res.Unscored())
}

func TestLoadErrors(t *testing.T) {
	mod := t.TempDir()
	good := filepath.Join(mod, "good.json")
	writeFile(t, good, `{"files":[]}`)
	bad := filepath.Join(mod, "bad.json")
	writeFile(t, bad, `{nope`)
	status := filepath.Join(mod, "status.json")
	writeFile(t, status, `{"files":[{"file_name":"a.go","mutations":[`+mut("X", "WAT", 1, 1)+`]}]}`)
	tests := map[string]*Spec{
		"outside":        {"../other", good},
		"missing dir":    {"./nope", good},
		"bad json":       {".", bad},
		"missing file":   {".", filepath.Join(mod, "absent.json")},
		"unknown status": {".", status},
	}
	for name, s := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := (&Loader{ModuleDir: mod}).Load([]*Spec{s})
			assert.Error(t, err)
		})
	}
}

func TestParseSpec(t *testing.T) {
	s, err := ParseSpec("./internal/x=/tmp/a=b.json")
	require.NoError(t, err)
	assert.Equal(t, &Spec{"./internal/x", "/tmp/a=b.json"}, s)
	for _, in := range []string{"nope", "=x", "x="} {
		_, err := ParseSpec(in)
		assert.Error(t, err, in)
	}
}
