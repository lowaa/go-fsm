package main

import (
	"time"

	"github.com/lowaa/go-statechart/examples/rollout"
)

// script is a deploy to replay: the plan, how the canary behaves, and what
// the people running it do, and when.
type script struct {
	title   string
	plan    rollout.Plan
	policy  rollout.Policy
	rate    func(t time.Duration) float64
	actions []action
	// end is when the replay stops, if it hasn't run out of timers.
	end time.Duration
}

type action struct {
	at  time.Duration
	say string
	do  func(*replay) error
}

const minute = time.Minute

var policy = rollout.Policy{Bake: 10 * minute, SampleEvery: 3 * minute, MaxErrorRate: 0.01, BreachAfter: 3}

var plan = rollout.Plan{Steps: []int{10, 25, 50, 100}, Gated: []int{3}}

var scripts = map[string]*script{
	"good": {
		title:  "a good deploy: a blip at 25%, a pause, and a gated step approved and promoted",
		plan:   plan,
		policy: policy,
		rate: func(t time.Duration) float64 {
			if t == 15*minute {
				return 0.02 // a blip: one bad sample, then a recovery
			}
			return 0.002
		},
		actions: []action{
			{0, "start", (*replay).start},
			{31 * minute, "pause", (*replay).pause},
			{34 * minute, "resume", (*replay).resume},
			{45 * minute, "approve step 3, as alice", approve(3, "alice")},
			{47 * minute, "promote", (*replay).promote},
		},
		end: 2 * time.Hour,
	},
	"bad": {
		title:  "a bad deploy: the canary fails at 25%, and rolls back",
		plan:   plan,
		policy: policy,
		rate: func(t time.Duration) float64 {
			if t >= 12*minute {
				return 0.04
			}
			return 0.003
		},
		actions: []action{
			{0, "start", (*replay).start},
			{13 * minute, "promote", (*replay).promote},
			{14 * minute, "approve step 3, as bob, too soon", approve(3, "bob")},
		},
		end: 2 * time.Hour,
	},
}
