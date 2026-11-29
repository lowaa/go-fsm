// Package fsmslog logs a machine's microsteps and dropped events to a
// *slog.Logger, as an fsm.Observer.
package fsmslog

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"

	"github.com/lowaa/go-fsm"
)

// Observer is an fsm.Observer that writes each microstep and each dropped
// event to a logger. Build one with New.
type Observer[State, Kind comparable, Event fsm.HasKind[Kind]] struct {
	logger *slog.Logger
	level  slog.Level
	attrs  []any
}

// Option tunes an Observer.
type Option func(*config)

type config struct {
	level slog.Level
	attrs []any
}

// WithLevel sets the level of the microstep line. The default is Info.
// Dropped events keep their own levels: Warn when unhandled, Debug when ignored.
func WithLevel(level slog.Level) Option {
	return func(c *config) { c.level = level }
}

// WithAttrs adds attrs to every line, such as the id of the agent that owns
// the machine.
func WithAttrs(attrs ...slog.Attr) Option {
	return func(c *config) {
		for _, a := range attrs {
			c.attrs = append(c.attrs, a)
		}
	}
}

// New returns an Observer that logs to logger. The logger is always the one
// passed in, never slog's default. Its type parameters can't be inferred from
// the arguments, so name them: fsmslog.New[State, Kind, Event](logger).
func New[State, Kind comparable, Event fsm.HasKind[Kind]](logger *slog.Logger, opts ...Option) *Observer[State, Kind, Event] {
	if logger == nil {
		panic("fsmslog: New needs a logger") // at construction, not at the first log line
	}
	c := &config{level: slog.LevelInfo}
	for _, o := range opts {
		o(c)
	}
	return &Observer[State, Kind, Event]{logger: logger, level: c.level, attrs: c.attrs}
}

var _ fsm.Observer[int, fsm.HasKind[int]] = (*Observer[int, int, fsm.HasKind[int]])(nil)

// Microstep logs a committed microstep: the event's kind, the transitions
// taken, and the leaves before and after. from is empty for the initial entry.
func (o *Observer[S, K, E]) Microstep(ev E, transitions []string, from, to *fsm.Snapshot[S]) {
	o.log(o.level, "fsm microstep", ev,
		slog.Any("transitions", transitions),
		slog.Any("from", leaves(from)),
		slog.Any("to", leaves(to)),
	)
}

// Dropped logs an event no transition took, with the leaves it was dropped
// in: at Warn when it was unhandled, at Debug when a transition ignored it
// on purpose.
func (o *Observer[S, K, E]) Dropped(ev E, unhandled bool, in *fsm.Snapshot[S]) {
	if unhandled {
		o.log(slog.LevelWarn, "fsm unhandled event", ev, slog.Any("in", leaves(in)))
		return
	}
	o.log(slog.LevelDebug, "fsm ignored event", ev, slog.Any("in", leaves(in)))
}

func (o *Observer[S, K, E]) log(level slog.Level, msg string, ev E, attrs ...slog.Attr) {
	args := make([]any, 0, len(o.attrs)+len(attrs)+1)
	args = append(args, slog.String("event", kindOf[K](ev)))
	for _, a := range attrs {
		args = append(args, a)
	}
	args = append(args, o.attrs...)
	o.logger.Log(context.Background(), level, msg, args...)
}

// kindOf is ev's kind, or "none" for a nil event, which Start may be given:
// a nil interface, or a nil pointer, whose Kind would panic.
func kindOf[K comparable, E fsm.HasKind[K]](ev E) string {
	if isNil(ev) {
		return "none"
	}
	return fmt.Sprintf("%v", ev.Kind())
}

func isNil(v any) bool {
	if v == nil {
		return true
	}
	switch r := reflect.ValueOf(v); r.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return r.IsNil()
	default:
		return false
	}
}

// leaves renders states with %v so the output reads the same in every
// handler, whatever the state type marshals to.
func leaves[S comparable](s *fsm.Snapshot[S]) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s.Leaves))
	for i, l := range s.Leaves {
		out[i] = fmt.Sprintf("%v", l)
	}
	return out
}
