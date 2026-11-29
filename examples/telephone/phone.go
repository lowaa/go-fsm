package telephone

import (
	"context"
	"fmt"
)

// Phone is one telephone line. It is driven by one goroutine, its owner's,
// which performs the effects Handle returns and reports their outcomes as
// events.
type Phone struct {
	m *machine
}

// New returns an on-hook phone.
func New(ctx context.Context) (*Phone, error) {
	def, err := Definition()
	if err != nil {
		return nil, fmt.Errorf("telephone: define: %w", err)
	}
	m := def.New(&Ctx{}, nil)
	if _, err := m.Start(ctx, OnHook{}); err != nil {
		return nil, fmt.Errorf("telephone: start: %w", err)
	}
	return &Phone{m: m}, nil
}

// Handle fires ev and returns what the phone asks to be done, in order. The
// effects of the moves that completed are returned even alongside an error.
func (p *Phone) Handle(ctx context.Context, ev Event) ([]Effect, error) {
	res, err := p.m.Fire(ctx, ev)
	if err != nil {
		return res.Effects, fmt.Errorf("telephone: %v: %w", ev.Kind(), err)
	}
	return res.Effects, nil
}

// State is the phone's active leaf state.
func (p *Phone) State() State { return p.m.Configuration()[0] }

// Is reports whether s, or any state inside it, is active: Is(Handset) is
// true whenever the receiver is off its hook.
func (p *Phone) Is(s State) bool { return p.m.Is(s) }

// Dialled is the digits dialled so far.
func (p *Phone) Dialled() string { return string(p.m.Context().Digits) }

// Caller is who is calling, while the phone rings or is answered.
func (p *Phone) Caller() string { return p.m.Context().Caller }
