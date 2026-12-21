package chartslog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
	"github.com/lowaa/go-statechart/chartslog"
)

type state string

type kind string

type event struct{ k kind }

func (e event) Kind() kind { return e.k }

type ctxData struct{}

func (c *ctxData) Clone() *ctxData { return c }

const (
	root   state = "Root"
	idle   state = "Idle"
	busy   state = "Busy"
	goKind kind  = "go"
	noKind kind  = "noop"
	xKind  kind  = "unknown"
)

type obs = chartslog.Observer[state, kind, event]

func newMachine(t *testing.T, o *obs) *statechart.Machine[state, kind, event, *ctxData, string] {
	t.Helper()
	def, err := statechart.Define(&statechart.Spec[state, kind, event, *ctxData, string]{
		Root: root,
		States: []statechart.StateSpec[state, event, *ctxData, string]{
			{ID: root, Type: statechart.Composite, Initial: idle},
			{ID: idle, Parent: root},
			{ID: busy, Parent: root},
		},
		Transitions: []statechart.TransitionSpec[state, kind, event, *ctxData, string]{
			{From: idle, On: goKind, To: busy},
			{From: idle, On: noKind, Type: statechart.Ignore},
		},
	})
	require.NoError(t, err)
	return def.New(&ctxData{}, &statechart.Options[state, event]{Observer: o})
}

func lines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	dec := json.NewDecoder(buf)
	for dec.More() {
		var m map[string]any
		require.NoError(t, dec.Decode(&m))
		out = append(out, m)
	}
	return out
}

func logger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestLogsMicrostepsAndDrops(t *testing.T) {
	var buf bytes.Buffer
	m := newMachine(t, chartslog.New[state, kind, event](logger(&buf)))
	ctx := context.Background()

	_, err := m.Start(ctx, event{goKind})
	require.NoError(t, err)
	_, err = m.Fire(ctx, event{noKind})
	require.NoError(t, err)
	_, err = m.Fire(ctx, event{goKind})
	require.NoError(t, err)
	_, err = m.Fire(ctx, event{xKind})
	require.ErrorIs(t, err, statechart.ErrUnhandled)

	got := lines(t, &buf)
	require.Len(t, got, 4)

	assert.Equal(t, "INFO", got[0]["level"])
	assert.Equal(t, "statechart microstep", got[0]["msg"])
	assert.Equal(t, "go", got[0]["event"])
	assert.Equal(t, []any{"Idle"}, got[0]["to"])
	assert.Empty(t, got[0]["from"], "Start's microstep comes from nothing")
	assert.Equal(t, []any{}, got[0]["transitions"], "and takes no transition")

	assert.Equal(t, "DEBUG", got[1]["level"])
	assert.Equal(t, "statechart ignored event", got[1]["msg"])
	assert.Equal(t, "noop", got[1]["event"])
	assert.Equal(t, []any{"Idle"}, got[1]["in"], "the leaves it was dropped in")

	assert.Equal(t, "INFO", got[2]["level"])
	assert.Equal(t, "statechart microstep", got[2]["msg"])
	assert.Equal(t, "go", got[2]["event"])
	assert.Equal(t, []any{"Idle"}, got[2]["from"])
	assert.Equal(t, []any{"Busy"}, got[2]["to"])
	assert.Equal(t, []any{"Idle --go--> Busy"}, got[2]["transitions"])

	assert.Equal(t, "WARN", got[3]["level"])
	assert.Equal(t, "statechart unhandled event", got[3]["msg"])
	assert.Equal(t, "unknown", got[3]["event"])
	assert.Equal(t, []any{"Busy"}, got[3]["in"])
}

// A choice's route is logged with the transition that took it, and a
// transition with no choice as it is.
func TestLogsTheBranchesTaken(t *testing.T) {
	var buf bytes.Buffer
	o := chartslog.New[state, kind, event](logger(&buf))
	o.Microstep(&statechart.Microstep[state, event]{Event: event{goKind}, Taken: []statechart.Taken[state]{
		{Name: "Idle --go--> Pick", Branches: []string{"busy", "then idle"}},
		{Name: "Busy --go--> Pick", Branches: []string{"busy"}},
		{Name: "Busy --go--> Idle"},
	}})
	got := lines(t, &buf)
	require.Len(t, got, 1)
	assert.Equal(t, []any{"Idle --go--> Pick [busy, then idle]", "Busy --go--> Pick [busy]", "Busy --go--> Idle"}, got[0]["transitions"])
}

// An event type that is an interface, as most are, may start a machine as
// nil: the engine never asks its kind, and the log says it had none.
type anyEvent = statechart.HasKind[kind]

// A pointer event type may start a machine with a nil pointer too.
type ptrEvent struct{ k kind }

func (e *ptrEvent) Kind() kind { return e.k }

func TestANilPointerStartEvent(t *testing.T) {
	var buf bytes.Buffer
	def, err := statechart.Define(&statechart.Spec[state, kind, *ptrEvent, *ctxData, string]{
		Root: root,
		States: []statechart.StateSpec[state, *ptrEvent, *ctxData, string]{
			{ID: root, Type: statechart.Composite, Initial: idle},
			{ID: idle, Parent: root},
			{ID: busy, Parent: root},
		},
		Transitions: []statechart.TransitionSpec[state, kind, *ptrEvent, *ctxData, string]{{From: idle, On: goKind, To: busy}},
	})
	require.NoError(t, err)
	m := def.New(&ctxData{}, &statechart.Options[state, *ptrEvent]{Observer: chartslog.New[state, kind, *ptrEvent](logger(&buf))})
	_, err = m.Start(context.Background(), nil)
	require.NoError(t, err)
	_, err = m.Fire(context.Background(), &ptrEvent{goKind})
	require.NoError(t, err)
	got := lines(t, &buf)
	require.Len(t, got, 2)
	assert.Equal(t, "none", got[0]["event"])
	assert.Equal(t, "go", got[1]["event"])
}

func TestANilStartEvent(t *testing.T) {
	var buf bytes.Buffer
	def, err := statechart.Define(&statechart.Spec[state, kind, anyEvent, *ctxData, string]{
		Root: root,
		States: []statechart.StateSpec[state, anyEvent, *ctxData, string]{
			{ID: root, Type: statechart.Composite, Initial: idle},
			{ID: idle, Parent: root, Entry: []statechart.Action[state, anyEvent, *ctxData, string]{{Name: "count", Fn: func(context.Context, *ctxData, anyEvent, statechart.Out[state, anyEvent, string]) {}}}},
			{ID: busy, Parent: root},
		},
		Transitions: []statechart.TransitionSpec[state, kind, anyEvent, *ctxData, string]{{From: idle, On: goKind, To: busy}},
	})
	require.NoError(t, err)
	m := def.New(&ctxData{}, &statechart.Options[state, anyEvent]{Observer: chartslog.New[state, kind, anyEvent](logger(&buf))})
	m.OnCommit(func(_ context.Context, c *statechart.Commit[state, anyEvent, *ctxData]) error {
		assert.Nil(t, c.Event)
		return nil
	})
	_, err = m.Start(context.Background(), nil)
	require.NoError(t, err)
	assert.Equal(t, []state{idle}, m.Configuration())
	got := lines(t, &buf)
	require.Len(t, got, 1)
	assert.Equal(t, "none", got[0]["event"])
}

func TestOptions(t *testing.T) {
	var buf bytes.Buffer
	o := chartslog.New[state, kind, event](logger(&buf),
		chartslog.WithLevel(slog.LevelDebug),
		chartslog.WithAttrs(slog.String("agent", "a1"), slog.Int("n", 7)),
	)
	m := newMachine(t, o)
	ctx := context.Background()
	_, err := m.Start(ctx, event{goKind})
	require.NoError(t, err)
	_, _ = m.Fire(ctx, event{xKind})

	got := lines(t, &buf)
	require.Len(t, got, 2)
	assert.Equal(t, "DEBUG", got[0]["level"])
	for _, l := range got {
		assert.Equal(t, "a1", l["agent"])
		assert.EqualValues(t, 7, l["n"])
	}
	assert.Equal(t, "WARN", got[1]["level"])
}

func TestNilSnapshotLogsNoLeaves(t *testing.T) {
	var buf bytes.Buffer
	o := chartslog.New[state, kind, event](logger(&buf))
	o.Microstep(&statechart.Microstep[state, event]{Event: event{goKind}})
	got := lines(t, &buf)
	require.Len(t, got, 1)
	assert.Nil(t, got[0]["from"])
}

func TestNewNeedsALogger(t *testing.T) {
	assert.PanicsWithValue(t, "chartslog: New needs a logger", func() { chartslog.New[state, kind, event](nil) })
}

// Notes are logged with their microstep, and nothing is formatted, or
// logged, when the level is off.
func TestNotesAndLevels(t *testing.T) {
	var buf bytes.Buffer
	o := chartslog.New[state, kind, event](logger(&buf))
	o.Microstep(&statechart.Microstep[state, event]{Event: event{goKind}, Notes: []statechart.Note[state]{{Text: "exit 3"}, {Text: "held by x"}}})
	got := lines(t, &buf)
	require.Len(t, got, 1)
	assert.Equal(t, []any{"exit 3", "held by x"}, got[0]["notes"])

	buf.Reset()
	quiet := chartslog.New[state, kind, event](slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})))
	quiet.Microstep(&statechart.Microstep[state, event]{Event: event{goKind}})
	quiet.Dropped(&statechart.Drop[state, event]{Event: event{xKind}, Unhandled: true})
	quiet.Dropped(&statechart.Drop[state, event]{Event: event{noKind}})
	assert.Empty(t, buf.String())
}

// countingEvent counts the calls to Kind, which formatting a line makes.
type countingEvent struct{ calls *int }

func (e countingEvent) Kind() kind { *e.calls++; return goKind }

// With its level off, the observer formats nothing at all.
func TestALevelOffFormatsNothing(t *testing.T) {
	calls := 0
	ev := countingEvent{&calls}
	var buf bytes.Buffer
	o := chartslog.New[state, kind, countingEvent](slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelError})))
	o.Microstep(&statechart.Microstep[state, countingEvent]{Event: ev})
	o.Dropped(&statechart.Drop[state, countingEvent]{Event: ev, Unhandled: true})
	o.Dropped(&statechart.Drop[state, countingEvent]{Event: ev})
	assert.Zero(t, calls)
	assert.Empty(t, buf.String())
}
