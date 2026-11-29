package ratchet

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBaselineRoundTripKeepsHeaderAndSorts(t *testing.T) {
	in := "# why this file exists\n\n./b 90.0\n. 75.5\n# another note\ntotal 80.0\n"
	b, err := ParseBaseline([]byte(in))
	require.NoError(t, err)
	assert.Equal(t, []string{"# why this file exists", "# another note"}, b.Header)

	path := filepath.Join(t.TempDir(), "baseline.txt")
	require.NoError(t, b.Write(path))
	back, err := ReadBaseline(path)
	require.NoError(t, err)
	assert.Equal(t, b.Header, back.Header)
	assert.Equal(t, b.Scores, back.Scores)
	assert.Equal(t, "# why this file exists\n# another note\n\n. 75.5\n./b 90.0\ntotal 80.0\n", back.Format())
}

func TestParseBaselineRejectsBadLines(t *testing.T) {
	for _, in := range []string{"./a", "./a x", "./a 1 2"} {
		_, err := ParseBaseline([]byte(in))
		assert.Error(t, err, in)
	}
}

func TestBaselineWriteCreatesItsDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quality_baseline", "coverage.txt")
	require.NoError(t, NewBaseline(nil).Write(path))
	assert.FileExists(t, path)
}
