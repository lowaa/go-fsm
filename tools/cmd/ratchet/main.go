package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	exitOK         = 0
	exitRegression = 1
	exitError      = 2
)

const usage = `usage:
  ratchet coverage --module DIR --baseline FILE --mode check|prune|rebaseline --profile FILE...
  ratchet mutation --module DIR --baseline FILE --mode check|prune|rebaseline --report PKG=FILE.json...`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	a := &app{stdout: stdout, stderr: stderr}
	code, err := a.dispatch(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		_, _ = fmt.Fprintln(stderr, "ratchet:", err)
		return exitError
	}
	return code
}

type app struct {
	stdout, stderr io.Writer
}

func (a *app) dispatch(args []string) (int, error) {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(a.stderr, usage)
		return exitError, errors.New("missing command")
	}
	switch args[0] {
	case "coverage":
		return a.coverage(args[1:])
	case "mutation":
		return a.mutation(args[1:])
	default:
		_, _ = fmt.Fprintln(a.stderr, usage)
		return exitError, fmt.Errorf("unknown command %q", args[0])
	}
}

// listFlag is a repeatable string flag.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }

func (l *listFlag) Set(v string) error {
	*l = append(*l, v)
	return nil
}

type commonFlags struct {
	module, baseline, mode string
}

func (c *commonFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&c.module, "module", "", "module directory")
	fs.StringVar(&c.baseline, "baseline", "", "baseline file")
	fs.StringVar(&c.mode, "mode", "", "check, prune or rebaseline")
}

func (c *commonFlags) validate() error {
	if c.module == "" || c.baseline == "" {
		return errors.New("--module and --baseline are required")
	}
	switch c.mode {
	case modeCheck, modePrune, modeRebaseline:
		return nil
	}
	return fmt.Errorf("--mode must be check, prune or rebaseline, got %q", c.mode)
}

func (a *app) newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet("ratchet "+name, flag.ContinueOnError)
	fs.SetOutput(a.stderr)
	return fs
}
