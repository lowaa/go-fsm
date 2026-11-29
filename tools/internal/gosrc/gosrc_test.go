package gosrc

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHasSource(t *testing.T) {
	dir := t.TempDir()
	for rel, content := range map[string]string{
		"root.go":             "package m\n",
		"x/x.go":              "package x\n",
		"onlytests/a_test.go": "package a\n",
		"notgo/readme.txt":    "hi\n",
	} {
		p := filepath.Join(dir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	}
	assert.True(t, HasSource(dir, "."))
	assert.True(t, HasSource(dir, "./x"))
	assert.False(t, HasSource(dir, "./onlytests"))
	assert.False(t, HasSource(dir, "./notgo"))
	assert.False(t, HasSource(dir, "./deleted"))
}
