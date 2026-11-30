package fsmactor

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-fsm"
)

type markFx struct{ name string }

const (
	sGo   kind = iota + 400 // idle -> busy, emitting "go", and raising sThen
	sThen                   // log "then", emitting "then"
)

// seen is what the Runner was given with one effect.
type seen struct {
	effect string
	step   *stepT
	ev     event
	start  bool
	config []st
	log    []string
}

// stepRunner records what it's given with each markFx.
type stepRunner struct {
	inner *fakeRunner
	seen  chan seen
}

func (r *stepRunner) Run(ctx context.Context, f any, s *stepT) {
	m, ok := f.(markFx)
	if !ok {
		r.inner.Run(ctx, f, s)
		return
	}
	r.seen <- seen{effect: m.name, step: s, ev: s.Event, start: s.Start, config: s.View.Configuration(), log: slices.Clone(s.Ctx.log)}
}

func withStepRunner(sr *stepRunner) option {
	return func(r *rig, c *config, x *tctx) {
		sr.inner = r.runner
		c.Runner = sr
		def, err := fsm.Define(&fsm.Spec[st, kind, event, *tctx, any]{
			Root: root,
			States: []fsm.StateSpec[st, event, *tctx, any]{
				{ID: root, Type: fsm.Composite, Initial: idle},
				{ID: idle, Parent: root, Entry: do("hello", func(_ *tctx, _ event, o outT) { o.Emit(markFx{"hello"}) })},
				{ID: busy, Parent: root},
			},
			Transitions: []trans{
				{From: idle, On: sGo, To: busy, Do: do("go", func(_ *tctx, ev event, o outT) {
					o.Emit(markFx{"go"})
					o.Raise(event{k: sThen})
				})},
				internal(sThen, "then", func(c *tctx, _ event, o outT) {
					c.log = append(c.log, "then")
					o.Emit(markFx{"then"})
				}),
			},
		})
		require.NoError(r.t, err)
		m := def.New(x, nil)
		m.OnCommit(r.store.commit)
		c.Machine = m
	}
}

// The Runner sees the machine as the event's Fire left it, its raised
// events included, with the event that started it, the same Step for each
// of its effects.
func TestRunnerIsGivenTheStep(t *testing.T) {
	sr := &stepRunner{seen: make(chan seen, 8)}
	r := newRig(t, withStepRunner(sr)).run()

	hello := recv(t, sr.seen, "start's effect")
	assert.True(t, hello.start)
	assert.Equal(t, note("start"), hello.ev)
	assert.Equal(t, []st{idle}, hello.config)
	assert.Same(t, r.a.work, hello.step.Work)

	ev := event{k: sGo, arg: "x"}
	r.post(ev)
	r.next()
	goSeen, thenSeen := recv(t, sr.seen, "go's effect"), recv(t, sr.seen, "then's effect")
	for _, s := range []seen{goSeen, thenSeen} {
		assert.False(t, s.start, s.effect)
		assert.Equal(t, ev, s.ev, "the event fired, not the one raised: %s", s.effect)
		assert.Equal(t, []st{busy}, s.config, "after the whole Fire: %s", s.effect)
		assert.Equal(t, []string{"then"}, s.log, "the raised event's change too: %s", s.effect)
		assert.Same(t, r.a.work, s.step.Work)
	}
	assert.Equal(t, "go", goSeen.effect, "in order")
	assert.Same(t, goSeen.step, thenSeen.step, "one Step for the event's effects")
}
