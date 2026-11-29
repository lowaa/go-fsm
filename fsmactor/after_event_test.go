package fsmactor

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
