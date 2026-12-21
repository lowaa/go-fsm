// Package chartslog logs a machine's microsteps and dropped events to a
// *slog.Logger, as a statechart.Observer.
package chartslog

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"

	"github.com/lowaa/go-statechart"
)

// Observer is a statechart.Observer that writes each microstep and each dropped
// event to a logger. Build one with New.
type Observer[State, Kind comparable, Event statechart.HasKind[Kind]] struct {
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
// the arguments, so name them: chartslog.New[State, Kind, Event](logger).
func New[State, Kind comparable, Event statechart.HasKind[Kind]](logger *slog.Logger, opts ...Option) *Observer[State, Kind, Event] {
	if logger == nil {
		panic("chartslog: New needs a logger") // at construction, not at the first log line
	}
	c := &config{level: slog.LevelInfo}
	for _, o := range opts {
		o(c)
	}
	return &Observer[State, Kind, Event]{logger: logger, level: c.level, attrs: c.attrs}
}

var _ statechart.Observer[int, statechart.HasKind[int]] = (*Observer[int, int, statechart.HasKind[int]])(nil)

// Microstep logs a committed microstep: the event's kind, the transitions
// taken, the leaves before and after, and the notes, if any. From is empty
// for the initial entry. A transition through a choice is logged with the
// branches it took, as "name [branch, branch]".
func (o *Observer[S, K, E]) Microstep(m *statechart.Microstep[S, E]) {
	if !o.logger.Enabled(context.Background(), o.level) {
		return
	}
	names := make([]string, len(m.Taken))
	for i, tk := range m.Taken {
		names[i] = tk.Name
		if len(tk.Branches) > 0 {
			names[i] += " [" + strings.Join(tk.Branches, ", ") + "]"
		}
	}
	attrs := []slog.Attr{
		slog.Any("transitions", names),
		slog.Any("from", leaves(m.From)),
		slog.Any("to", leaves(m.To)),
	}
	if len(m.Notes) > 0 {
		notes := make([]string, len(m.Notes))
		for i, n := range m.Notes {
			notes[i] = n.Text
		}
		attrs = append(attrs, slog.Any("notes", notes))
	}
	o.log(o.level, "statechart microstep", m.Event, attrs...)
}

// Dropped logs an event no transition took, with the leaves it was dropped
// in: at Warn when it was unhandled, at Debug when a transition ignored it
// on purpose.
func (o *Observer[S, K, E]) Dropped(d *statechart.Drop[S, E]) {
	level, msg := slog.LevelDebug, "statechart ignored event"
	if d.Unhandled {
		level, msg = slog.LevelWarn, "statechart unhandled event"
	}
	if !o.logger.Enabled(context.Background(), level) {
		return
	}
	o.log(level, msg, d.Event, slog.Any("in", leaves(d.In)))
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
func kindOf[K comparable, E statechart.HasKind[K]](ev E) string {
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
func leaves[S comparable](s *statechart.Snapshot[S]) []string {
	if s == nil {
		return nil
	}
	out := make([]string, len(s.Leaves))
	for i, l := range s.Leaves {
		out[i] = fmt.Sprintf("%v", l)
	}
	return out
}
