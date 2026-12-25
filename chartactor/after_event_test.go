package chartactor

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lowaa/go-statechart"
)

// AfterEvent runs after every event the actor handles, those that failed
// included, so the status is never behind the machine.
func TestAfterEventAfterEveryEvent(t *testing.T) {
	r := newRig(t).run()
	r.post(note("a"))
	assert.Equal(t, []string{"a"}, r.next().log)
	r.post(event{k: kFail})
	assert.Equal(t, []string{"a"}, r.next().log)
	recv(t, r.errs, "OnError")
	r.call(context.Background(), callOf(kBegin, ""))
	assert.Equal(t, []st{busy}, r.next().config)
	none(t, r.published, "publish for nothing")
}

// The status is read without queuing, so a busy actor doesn't hold it up.
func TestPublishedStatusReadableWhileBusy(t *testing.T) {
	r := newRig(t).run()
	r.post(note("a"))
	r.next()
	r.block()
	r.post(note("b"))
	assert.Equal(t, []string{"a"}, r.status().log)
	r.unblock()
	r.next()
	assert.Equal(t, []string{"a", "b"}, r.next().log)
	require.Equal(t, []string{"a", "b"}, r.status().log)
}

// startRun runs r's actor without taking the first status, so the test can.
func startRun(r *rig) {
	r.ran = true
	go func() { r.runDone <- r.a.Run(context.Background()) }()
}

// AfterEvent is told which event it follows and how it went, so the owner
// can log a refused move.
func TestAfterEventIsToldTheEventAndItsError(t *testing.T) {
	r := newRig(t)
	startRun(r)
	s := r.next()
	assert.True(t, s.start, "the machine's own start")
	assert.Equal(t, note("start"), s.ev)
	require.NoError(t, s.err)

	r.post(note("a"))
	s = r.next()
	assert.Equal(t, note("a"), s.ev)
	assert.False(t, s.start)
	require.NoError(t, s.err)

	r.post(event{k: kFail})
	s = r.next()
	assert.Equal(t, event{k: kFail}, s.ev)
	require.ErrorIs(t, s.err, statechart.ErrUnhandled)
	assert.False(t, s.held, "no retry for an error that isn't a refused commit")
	recv(t, r.errs, "OnError")
}

func TestAfterEventForARestoredMachine(t *testing.T) {
	started := func(r *rig, c *config, x *tctx) {
		m := definition(r.t).New(x, nil)
		m.OnCommit(r.store.commit)
		_, err := m.Start(context.Background(), note("earlier"))
		require.NoError(r.t, err)
		c.Machine = m
	}
	r := newRig(t, started)
	startRun(r)
	s := r.next()
	assert.True(t, s.start, "Run found the machine started")
	assert.Equal(t, note("start"), s.ev)
	require.NoError(t, s.err)
}

func TestAfterEventSaysARefusedCommitIsHeld(t *testing.T) {
	t.Run("with a retry", func(t *testing.T) {
		r := newRig(t, withRetry(retryAfter)).run()
		r.store.refuseNext("a", 1)
		r.post(note("a"))
		s := r.next()
		require.ErrorIs(t, s.err, statechart.ErrCommit)
		assert.True(t, s.held)
		r.clock.Advance(retryAfter)
		s = r.next()
		require.NoError(t, s.err, "the retry")
		assert.False(t, s.held)
	})
	t.Run("without", func(t *testing.T) {
		r := newRig(t).run()
		r.store.refuseNext("a", 1)
		r.post(note("a"))
		s := r.next()
		require.ErrorIs(t, s.err, statechart.ErrCommit)
		assert.False(t, s.held)
		recv(t, r.errs, "OnError")
	})
}

// The events an error leaves unhandled are dropped, so AfterEvent is told
// which: the raised event that failed, and those raised behind it. OnError
// still gets the posted event, once.
func TestAfterEventIsToldTheUnprocessedEvents(t *testing.T) {
	t.Run("a raised event fails", func(t *testing.T) {
		r := newRig(t).run()
		posted := event{k: kFailThenNote, arg: "x"}
		r.post(posted)
		s := r.next()
		require.ErrorIs(t, s.err, statechart.ErrUnhandled)
		assert.Equal(t, []event{{k: kFail}, note("x+")}, s.unprocessed)
		assert.Equal(t, posted, recv(t, r.errs, "OnError").ev)

		r.post(note("y"))
		assert.Empty(t, r.next().unprocessed, "an event that went through")
		none(t, r.errs, "a second OnError")
		r.committed("x", "y")
	})
	t.Run("a refused commit with no retry", func(t *testing.T) {
		r := newRig(t).run()
		r.store.refuseNext("x1", 1)
		r.post(event{k: kPair, arg: "x"})
		s := r.next()
		require.ErrorIs(t, s.err, statechart.ErrCommit)
		assert.Equal(t, []event{note("x1"), note("x2")}, s.unprocessed)
	})
	t.Run("a refused commit held for its retry", func(t *testing.T) {
		r := newRig(t, withRetry(retryAfter)).run()
		r.store.refuseNext("x1", 1)
		r.post(event{k: kPair, arg: "x"})
		s := r.next()
		require.True(t, s.held)
		assert.Empty(t, s.unprocessed, "the actor retries them itself")
	})
}
