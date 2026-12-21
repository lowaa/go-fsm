package statechart

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/golden")

const goldenDir = "testdata/golden"

// The rows of the generated-file marker list the files by pattern: a bare
// `*` would also match the .gitattributes itself.
const goldenAttributes = `# Written by go test -run TestGolden -update (introspect_test.go)
*.mermaid linguist-generated=true
*.txt linguist-generated=true
`

// kitchen has a choice with a named branch that has actions and effects,
// guards, actions, effects, an unused state, and an
// internal, a reenter and an ignore transition, and an ID that isn't a Mermaid
// identifier.
func kitchen() *tspec {
	return &tspec{
		Root: "Root",
		States: []tstate{
			comp("Root", "", "Idle"),
			leaf("Idle", "Root"),
			{ID: "Route", Parent: "Root", Type: Choice, Branches: []BranchSpec[string, ev, *tctx, string]{
				{Name: "go to work", When: when(1), To: "Busy", Do: []tact{incAct()}, Emit: []string{"routed"}},
				{When: ctxIs(2), To: "wait-ing"}, {To: "Idle"},
			}},
			logged(comp("Busy", "Root", "Step")),
			leaf("Step", "Busy"),
			leaf("wait-ing", "Root"),
			{ID: "Spare", Parent: "Root", Unused: true},
		},
		Transitions: []ttrans{
			{From: "Idle", On: "submit", To: "Route"},
			{From: "Step", On: "tick", When: inState("Step"), Do: []tact{incAct(), logAct("note")}, Emit: []string{"ticked"}, To: "wait-ing"},
			{From: "Step", On: "tick", Else: true, Type: Reenter},
			{From: "Busy", On: "poke", Type: Internal, Do: []tact{incAct()}},
			{From: "Busy", On: "reset", Type: Reenter, To: "Step"},
			{From: "wait-ing", On: "poke", Type: Ignore},
			{Name: "finish", From: "wait-ing", On: "done", To: "Idle", Emit: []string{"finished"}},
		},
	}
}

var goldenSpecs = map[string]func() *tspec{
	"regions":      regions,
	"base":         base,
	"history_deep": func() *tspec { return held(DeepHistory, "") },
	"kitchen":      kitchen,
}

func TestGolden(t *testing.T) {
	if *update {
		require.NoError(t, os.MkdirAll(goldenDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(goldenDir, ".gitattributes"), []byte(goldenAttributes), 0o644))
	}
	for name, spec := range goldenSpecs {
		def := define(t, spec())
		t.Run(name, func(t *testing.T) {
			checkGolden(t, filepath.Join(goldenDir, name+".mermaid"), def.Mermaid())
			checkGolden(t, filepath.Join(goldenDir, name+".txt"), def.Describe())
			if name == "kitchen" { // the one with an ignore
				checkGolden(t, filepath.Join(goldenDir, name+".ignores.mermaid"), def.Mermaid(ShowIgnores()))
			}
		})
	}
}

func checkGolden(t *testing.T, path, got string) {
	t.Helper()
	if *update {
		require.NoError(t, os.WriteFile(path, []byte(got), 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "run go test -run TestGolden -update to write it")
	assert.Equal(t, string(want), got)
}

func TestIntrospectionIsDeterministic(t *testing.T) {
	for name, spec := range goldenSpecs {
		t.Run(name, func(t *testing.T) {
			a, b := define(t, spec()), define(t, spec())
			assert.Equal(t, a.Mermaid(), a.Mermaid(), "one definition, twice")
			assert.Equal(t, a.Describe(), a.Describe(), "one definition, twice")
			assert.Equal(t, a.Mermaid(), b.Mermaid(), "two definitions of one spec")
			assert.Equal(t, a.Describe(), b.Describe(), "two definitions of one spec")
		})
	}
}

func TestDescribeNotesAnUnusedStatesInitialToo(t *testing.T) {
	s := base()
	spare := comp("Spare", "Root", "s1")
	spare.Unused = true
	s.States = append(s.States, spare, leaf("s1", "Spare"))
	assert.Contains(t, define(t, s).Describe(), "Spare (composite) initial s1 unused\n")
}

func TestStatesAreInDocumentOrder(t *testing.T) {
	def := define(t, kitchen())
	assert.Equal(t, []string{"Root", "Idle", "Route", "Busy", "Step", "wait-ing", "Spare"}, def.States())
	assert.Equal(t, []string{"Root", "P", "R1", "x1", "y1", "R2", "x2", "y2", "Out"}, define(t, regions()).States())
}
