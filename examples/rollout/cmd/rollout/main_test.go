package main

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "rewrite testdata/golden")

// The audit log of each scripted deploy, which the simulation keeps in step
// with the actor, so it is the same on every run.
func TestGolden(t *testing.T) {
	for deploy := range scripts {
		t.Run(deploy, func(t *testing.T) {
			var out, logs bytes.Buffer
			require.NoError(t, run(deploy, &out, &logs))

			golden := filepath.Join("testdata", "golden", deploy+".golden")
			if *update {
				require.NoError(t, os.WriteFile(golden, out.Bytes(), 0o600))
				return
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err)
			assert.Equal(t, string(want), out.String(), "stale: go test -run TestGolden -update")
		})
	}
}

// chartslog logs a line for every microstep, which the audit log has a row for.
func TestLogsEveryMicrostep(t *testing.T) {
	var out, logs bytes.Buffer
	require.NoError(t, run("bad", &out, &logs))
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	require.NotEmpty(t, lines)
	for _, l := range lines {
		assert.True(t, strings.HasPrefix(l, `level=INFO msg="statechart microstep"`), l)
	}
	assert.Equal(t, strings.Count(out.String(), "=> ["), len(lines))
	assert.Contains(t, logs.String(), `to=[RollingBack] notes="[rolling back: health breached]"`)
}

func TestUnknownDeploy(t *testing.T) {
	assert.ErrorContains(t, run("ugly", &bytes.Buffer{}, &bytes.Buffer{}), `no deploy "ugly"`)
}

type failingWriter struct{}

var errWrite = errors.New("disk full")

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

func TestWriteErrorEndsTheReplay(t *testing.T) {
	assert.ErrorIs(t, run("good", failingWriter{}, &bytes.Buffer{}), errWrite)
}
