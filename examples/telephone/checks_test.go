package telephone

import (
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart/charttest"
)

var update = flag.Bool("update", false, "rewrite the diagram in README.md")

func TestContextDeepClone(t *testing.T) {
	charttest.AssertDeepClone(t, &Ctx{Digits: []rune("555"), Caller: "alice"})
}

// Every event in every reachable configuration is handled, if only by an
// Ignore: nothing is left to an allow func.
func TestEveryEventIsHandledEverywhere(t *testing.T) {
	def, err := Definition()
	require.NoError(t, err)
	charttest.AssertExhaustive(t, def, &charttest.Exploration[State, Event, *Ctx, Effect]{
		NewCtx: func() *Ctx { return &Ctx{} },
		// The digits dialled so far are in the context, and decide where
		// the number goes, so they're part of what makes two configurations
		// different. Two keys keep it small: 5 starts a number the phone
		// routes, 1 one it sends to the recording.
		Key:   func(c *Ctx) string { return string(c.Digits) + "|" + c.Caller },
		Start: OnHook{},
		Events: []Event{
			OffHook{}, OnHook{}, Digit{D: '5'}, Digit{D: '1'}, Incoming{From: "alice"}, CallerGone{},
			Routed{}, Busy{}, NoSuchNumber{}, Answered{}, RemoteHangUp{}, Timeout{},
		},
		Reach: []State{
			Idle, Ringing, DialTone, Dialing, Connecting, RingBack, Talking,
			BusyTone, Recording, Disconnected, Warble,
		},
	})
}

const (
	readme     = "README.md"
	diagramTop = "<!-- diagram:start -->"
	diagramEnd = "<!-- diagram:end -->"
)

func diagramBlock(t *testing.T) string {
	t.Helper()
	def, err := Definition()
	require.NoError(t, err)
	return diagramTop + "\n```mermaid\n" + def.Mermaid() + "```\n" + diagramEnd
}

// The README embeds the diagram, so it can't drift from the code. Run
// "go test ./examples/telephone -update" to rewrite it.
func TestReadmeDiagramMatchesMermaid(t *testing.T) {
	raw, err := os.ReadFile(readme)
	require.NoError(t, err)
	text := string(raw)
	start := strings.Index(text, diagramTop)
	end := strings.Index(text, diagramEnd)
	require.True(t, start >= 0 && end > start, "README.md needs %s and %s markers", diagramTop, diagramEnd)
	end += len(diagramEnd)

	want := diagramBlock(t)
	if *update {
		text = text[:start] + want + text[end:]
		require.NoError(t, os.WriteFile(readme, []byte(text), 0o600))
		return
	}
	assert.Equal(t, want, text[start:end], "README diagram is stale: run go test ./examples/telephone -update")
}

func TestDescribeNamesTheGuards(t *testing.T) {
	def, err := Definition()
	require.NoError(t, err)
	assert.Contains(t, def.Describe(), "completes the number")
}
