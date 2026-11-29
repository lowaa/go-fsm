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

var update = flag.Bool("update", false, "rewrite testdata/session.golden")

func transcript(t *testing.T, script string) string {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, run(strings.NewReader(script), &out))
	return out.String()
}

func TestSessionMatchesGolden(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("testdata", "session.in"))
	require.NoError(t, err)
	got := transcript(t, string(script))

	golden := filepath.Join("testdata", "session.golden")
	if *update {
		require.NoError(t, os.WriteFile(golden, []byte(got), 0o600))
		return
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err)
	assert.Equal(t, string(want), got)
}

func TestExchangeOutcomes(t *testing.T) {
	tests := []struct {
		number string
		want   string
	}{
		{"5551234", "brrr... brrr... (ring-back"},
		{"5550000", "beep beep beep (busy)"},
		{"4441234", "not in service"},
	}
	for _, tt := range tests {
		t.Run(tt.number, func(t *testing.T) {
			assert.Contains(t, transcript(t, "lift\ndial "+tt.number+"\n"), tt.want)
		})
	}
}

func TestBadInputIsExplainedNotFatal(t *testing.T) {
	got := transcript(t, "bogus\ndial\ndial 12x\nring\n\nquit\nlift\n")
	assert.Contains(t, got, `?? "bogus": unknown command`)
	assert.Equal(t, 2, strings.Count(got, "dial what?"))
	assert.Contains(t, got, "ring who?")
	assert.NotContains(t, got, "dial tone", "nothing after quit runs")
}

func TestEndOfInputEndsTheSession(t *testing.T) {
	assert.Contains(t, transcript(t, "lift\n"), "~ dial tone ~")
}

type failingWriter struct{}

var errWrite = errors.New("disk full")

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

func TestWriteErrorEndsTheSession(t *testing.T) {
	err := run(strings.NewReader("lift\n"), failingWriter{})
	assert.ErrorIs(t, err, errWrite)
}

type failingReader struct{}

var errRead = errors.New("line dead")

func (failingReader) Read([]byte) (int, error) { return 0, errRead }

func TestReadErrorEndsTheSession(t *testing.T) {
	err := run(failingReader{}, &bytes.Buffer{})
	assert.ErrorIs(t, err, errRead)
}

func TestOverlongLineIsExplained(t *testing.T) {
	var out bytes.Buffer
	err := run(strings.NewReader("lift\n"+strings.Repeat("x", maxLine+1)+"\n"), &out)
	require.ErrorIs(t, err, errLineTooLong)
	assert.ErrorContains(t, err, "reading commands")
	assert.Contains(t, out.String(), "dial tone", "the lines before it were played")

	// A line at the bound is fine.
	assert.NoError(t, run(strings.NewReader(strings.Repeat("x", maxLine-1)+"\n"), &bytes.Buffer{}))
}
