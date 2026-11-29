// Package gosrc answers questions about Go source on disk.
package gosrc

import (
	"os"
	"path/filepath"
	"strings"
)

// HasSource reports whether the package directory (relative to moduleDir)
// still holds a non-test .go file.
func HasSource(moduleDir, pkg string) bool {
	entries, err := os.ReadDir(filepath.Join(moduleDir, filepath.FromSlash(pkg)))
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			return true
		}
	}
	return false
}
