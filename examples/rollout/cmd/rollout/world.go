package main

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/lowaa/go-statechart/examples/rollout"
)

// clock is simulated time, which moves only when the replay moves it, one
// timer at a time.
type clock struct {
	mu     sync.Mutex
	now    time.Duration
	seq    int
	timers []*timer
}

type timer struct {
	c       *clock
	at      time.Duration
	seq     int
	f       func()
	pending bool
}

func (c *clock) AfterFunc(d time.Duration, f func()) rollout.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	t := &timer{c: c, at: c.now + d, seq: c.seq, f: f, pending: true}
	c.timers = append(c.timers, t)
	return t
}

func (t *timer) Stop() bool {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	was := t.pending
	t.pending = false
	return was
}

// moveTo moves time on to t, with no timer due before it.
func (c *clock) moveTo(t time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = max(c.now, t)
}

func (c *clock) Now() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// fireNext moves time to the soonest timer due by deadline and fires it, on
// the caller's goroutine. It reports false when none is due by then.
func (c *clock) fireNext(deadline time.Duration) bool {
	c.mu.Lock()
	var first *timer
	for _, t := range c.timers {
		if t.pending && t.at <= deadline && (first == nil || t.at < first.at || t.at == first.at && t.seq < first.seq) {
			first = t
		}
	}
	if first == nil {
		c.mu.Unlock()
		return false
	}
	c.now, first.pending = first.at, false
	c.mu.Unlock()
	first.f()
	return true
}

// cluster is a cluster that does as it's asked at once.
type cluster struct{}

func (cluster) CreateCanary(context.Context) error   { return nil }
func (cluster) SetWeight(context.Context, int) error { return nil }
func (cluster) DeleteCanary(context.Context) error   { return nil }

// metrics is the canary's error rate as a function of simulated time.
type metrics struct {
	clock *clock
	rate  func(t time.Duration) float64
}

func (m *metrics) ErrorRate(context.Context) (float64, error) { return m.rate(m.clock.Now()), nil }

// printer serialises the replay's lines and the audit rows, which the
// actor's goroutine prints, and remembers the first write error.
type printer struct {
	mu    sync.Mutex
	w     io.Writer
	clock *clock
	err   error
}

func (p *printer) say(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		_, p.err = fmt.Fprintf(p.w, "%8s  "+format+"\n", append([]any{p.clock.Now()}, args...)...)
	}
}

func (p *printer) failed() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// audit is the audit store: it prints each row as it is appended. Only the
// actor's goroutine appends, from the commit hook.
type audit struct {
	p    *printer
	rows []*rollout.Row
}

func (a *audit) Append(_ context.Context, row *rollout.Row) error {
	a.rows = append(a.rows, row)
	moves := strings.Join(row.Taken, "; ")
	if moves == "" {
		moves = "(enter)"
	}
	a.p.say("%-12s %s  => %v", row.Event, moves, row.Snapshot.Leaves)
	for _, n := range []struct {
		region string
		notes  []string
	}{{"traffic", row.Traffic}, {"health", row.Health}, {"note", row.Notes}} {
		for _, text := range n.notes {
			a.p.say("%-12s   %s: %s", "", n.region, text)
		}
	}
	// A row that can't be printed is the printer's error, which ends the
	// replay; refusing it would only hold the rollout for a retry.
	return nil
}
