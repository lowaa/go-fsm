package connsup

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// errConn is a connection whose Close fails.
type errConn struct{ fakeConn }

func (*errConn) Close() error { return errBoom }

// The runner's corners the scenarios don't reach: a ping for a connection
// that's gone, a close of one that's gone, and a close that fails.
func TestRunnerCorners(t *testing.T) {
	var logs bytes.Buffer
	cfg := (&Config{Dialer: newFakeDialer(), Logger: slog.New(slog.NewTextHandler(&logs, nil))}).withDefaults()
	r := newRunner(cfg)

	ev, ok := r.ping(context.Background(), Ping{Seq: 1, Attempt: 9})
	assert.True(t, ok)
	assert.Equal(t, PingFailed{Seq: 1, Err: errNoConn}, ev)

	r.closeConn(CloseConn{Attempt: 9, Reason: "gone"}, nil) // nothing to close, so no work

	r.conns[1] = &errConn{}
	r.close()
	assert.Contains(t, logs.String(), "close connection")
	assert.Empty(t, r.conns)
}

func TestConfigDefaults(t *testing.T) {
	c := (&Config{Dialer: newFakeDialer()}).withDefaults()
	assert.Equal(t, SystemClock{}, c.Clock)
	assert.Equal(t, time.Second, c.CommitRetry)
	assert.Equal(t, DefaultPolicy, c.Policy)
	assert.NotNil(t, c.Logger)
}

// SystemClock is time.AfterFunc. A wait of no time needs no waiting.
func TestSystemClock(t *testing.T) {
	fired := make(chan struct{})
	SystemClock{}.AfterFunc(0, func() { close(fired) })
	recv(t, fired, "the real timer")
}
