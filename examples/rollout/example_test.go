package rollout_test

import (
	"context"

	"github.com/lowaa/go-statechart/examples/rollout"
)

// usingIt is the README's "Using it", compiled, so it can't rot:
// TestReadmeUsingIt checks the README shows this body as it is.
func usingIt(ctx, shutdownCtx context.Context, cluster rollout.Cluster, metrics rollout.Metrics, store rollout.AuditStore) (int, error) {
	// using:start
	ctl, err := rollout.New(&rollout.Config{
		Plan:    rollout.Plan{Steps: []int{10, 25, 50, 100}, Gated: []int{3}},
		Cluster: cluster, Metrics: metrics, Audit: store,
	})
	if err != nil {
		return 0, err
	}
	go func() { _ = ctl.Run(ctx) }()
	defer func() { _ = ctl.Close(shutdownCtx) }()
	if err := ctl.Start(); err != nil {
		return 0, err
	}
	// ...
	a := ctl.NewApproval(3, "alice")
	// ... store a, then send it ...
	if err := ctl.Approve(ctx, a); err != nil {
		return 0, err
	}
	return ctl.Promote(ctx)
	// using:end
}

// usingIt is compiled, not run: it needs a real cluster.
var _ = usingIt
