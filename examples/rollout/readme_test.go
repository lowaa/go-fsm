package rollout

import (
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "rewrite the diagram in README.md")

const (
	readme       = "README.md"
	diagramStart = "<!-- diagram:start -->\n"
	diagramEnd   = "<!-- diagram:end -->"
)

func diagramBlock() string {
	return "```mermaid\n" + NewDefinition().Mermaid() + "```\n"
}

// The README is hand-written, except for the diagram between the markers,
// which is Mermaid() as it is now: go test -run TestReadmeDiagram -update
// rewrites it.
func TestReadmeDiagram(t *testing.T) {
	b, err := os.ReadFile(readme)
	require.NoError(t, err)
	text := string(b)
	start := strings.Index(text, diagramStart)
	end := strings.Index(text, diagramEnd)
	require.True(t, start >= 0 && end > start, "README.md needs %q and %q markers", diagramStart, diagramEnd)
	from := start + len(diagramStart)

	if *update {
		text = text[:from] + diagramBlock() + text[end:]
		require.NoError(t, os.WriteFile(readme, []byte(text), 0o600))
		return
	}
	assert.Equal(t, diagramBlock(), text[from:end], "the diagram is stale: go test -run TestReadmeDiagram -update")
}

const (
	usingStart = "<!-- using:start -->\n"
	usingEnd   = "<!-- using:end -->"
)

// usingItBlock is the body of usingIt in example_test.go, between its markers,
// as a Go block: its tabs one level less, as four spaces.
func usingItBlock(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("example_test.go")
	require.NoError(t, err)
	src := string(b)
	from := strings.Index(src, "// using:start\n")
	to := strings.Index(src, "\t// using:end")
	require.True(t, from >= 0 && to > from, "example_test.go needs its using markers")
	var out strings.Builder
	out.WriteString("```go\n")
	for _, line := range strings.SplitAfter(src[from+len("// using:start\n"):to], "\n") {
		line = strings.TrimPrefix(line, "\t")
		out.WriteString(strings.ReplaceAll(line, "\t", "    "))
	}
	out.WriteString("```\n")
	return out.String()
}

// The README's "Using it" is usingIt's body, which compiles: go test -run
// TestReadmeUsingIt -update rewrites it.
func TestReadmeUsingIt(t *testing.T) {
	b, err := os.ReadFile(readme)
	require.NoError(t, err)
	text := string(b)
	start := strings.Index(text, usingStart)
	end := strings.Index(text, usingEnd)
	require.True(t, start >= 0 && end > start, "README.md needs %q and %q markers", usingStart, usingEnd)
	from := start + len(usingStart)
	if *update {
		text = text[:from] + usingItBlock(t) + text[end:]
		require.NoError(t, os.WriteFile(readme, []byte(text), 0o600))
		return
	}
	assert.Equal(t, usingItBlock(t), text[from:end], "the snippet is stale: go test -run TestReadmeUsingIt -update")
}
