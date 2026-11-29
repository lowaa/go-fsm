package ratchet

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Baseline is a committed scores file. Header comments are kept so the file
// can explain itself and survive rewrites.
type Baseline struct {
	Header []string
	Scores *Scores
}

func NewBaseline(header []string) *Baseline {
	return &Baseline{Header: header, Scores: NewScores()}
}

// ReadBaseline wraps the os error, so callers can test for fs.ErrNotExist.
func ReadBaseline(path string) (*Baseline, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- path is supplied by the user on the command line
	if err != nil {
		return nil, fmt.Errorf("read baseline: %w", err)
	}
	b, err := ParseBaseline(data)
	if err != nil {
		return nil, fmt.Errorf("baseline %s: %w", path, err)
	}
	return b, nil
}

func ParseBaseline(data []byte) (*Baseline, error) {
	b := NewBaseline(nil)
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "":
		case strings.HasPrefix(line, "#"):
			b.Header = append(b.Header, line)
		default:
			if err := b.parseEntry(line); err != nil {
				return nil, fmt.Errorf("line %d: %w", n, err)
			}
		}
	}
	return b, sc.Err()
}

func (b *Baseline) parseEntry(line string) error {
	fields := strings.Fields(line)
	if len(fields) != 2 {
		return fmt.Errorf("want \"<package> <percent>\", got %q", line)
	}
	v, err := strconv.ParseFloat(fields[1], 64)
	if err != nil {
		return fmt.Errorf("bad percentage %q", fields[1])
	}
	if fields[0] == totalName {
		b.Scores.SetTotal(v)
		return nil
	}
	b.Scores.Packages[fields[0]] = v
	return nil
}

func (b *Baseline) Format() string {
	var sb strings.Builder
	for _, h := range b.Header {
		sb.WriteString(h + "\n")
	}
	if len(b.Header) > 0 {
		sb.WriteString("\n")
	}
	names := make([]string, 0, len(b.Scores.Packages))
	for name := range b.Scores.Packages {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&sb, "%s %.1f\n", name, b.Scores.Packages[name])
	}
	if b.Scores.Total != nil {
		fmt.Fprintf(&sb, "%s %.1f\n", totalName, *b.Scores.Total)
	}
	return sb.String()
}

// Write creates the baseline's directory too, for a project's first
// rebaseline.
func (b *Baseline) Write(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("write baseline: %w", err)
	}
	if err := os.WriteFile(path, []byte(b.Format()), 0o600); err != nil {
		return fmt.Errorf("write baseline: %w", err)
	}
	return nil
}
