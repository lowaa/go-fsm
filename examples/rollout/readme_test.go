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
