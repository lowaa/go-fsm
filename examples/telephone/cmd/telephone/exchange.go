package main

import (
	"strings"

	"github.com/lowaa/go-statechart/examples/telephone"
)

// busyNumber is the one number that is always engaged.
const busyNumber = "5550000"

// exchange is the simulated telephone exchange: it answers a Route request
// with the event the phone is waiting for.
type exchange struct{}

func (exchange) route(r telephone.Route) telephone.Event {
	switch {
	case r.Number == busyNumber:
		return telephone.Busy{}
	case strings.HasPrefix(r.Number, "555"):
		return telephone.Routed{}
	default:
		return telephone.NoSuchNumber{}
	}
}
