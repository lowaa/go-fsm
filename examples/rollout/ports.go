// Package rollout is an example of go-statechart: a canary-deployment controller.
// It shifts a share of the traffic to a canary in steps, bakes each step
// while it watches the canary's health, and rolls back when the health checks
// breach their limit. The machine decides, and a chartactor runs it: creating
// the canary, shifting traffic, sampling metrics and timers are effects, and
// each outcome comes back as an event.
//
// Everything outside the process is injected (Cluster, Metrics, AuditStore,
// Clock), so tests replace it and never wait for real time.
package rollout

import (
	"context"
	"time"

	"github.com/lowaa/go-statechart/chartactor"
)

// Cluster is where the canary runs. Each call must return once ctx is done:
// the controller cancels the work of a state it has left, and Close waits for
// every call.
type Cluster interface {
	// CreateCanary must succeed for a canary that exists already: a pause
	// and resume while preparing creates it again, and the cancelled create
	// may still be finishing.
	CreateCanary(ctx context.Context) error
	// SetWeight sends weight percent of the traffic to the canary.
	SetWeight(ctx context.Context, weight int) error
	DeleteCanary(ctx context.Context) error
}

// Metrics is the canary's health.
type Metrics interface {
	// ErrorRate is the canary's share of failed requests, from 0 to 1. It must
	// return once ctx is done.
	ErrorRate(ctx context.Context) (float64, error)
}

// AuditStore keeps the audit log, one row per microstep. Append refusing a
// row refuses the move it records.
type AuditStore interface {
	Append(ctx context.Context, row *Row) error
}

// Clock is the controller's only source of time, which the actor's timers
// and its retries use. Timer is what it returns.
type (
	Clock = chartactor.Clock
	Timer = chartactor.Timer
)

// SystemClock is the Clock backed by package time.
type SystemClock struct{}

// AfterFunc calls f in its own goroutine after d.
func (SystemClock) AfterFunc(d time.Duration, f func()) Timer {
	return time.AfterFunc(d, f)
}
