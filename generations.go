package statechart

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// Generations hands out and checks generation numbers by name, so an event
// that carries one can be told apart from a stale event: a timer that fired
// after it was stopped or armed again, a message from a conversation that has
// been replaced, the outcome of an effect the machine has moved past.
//
// Keep it by value in the context. The zero value is ready to use, Clone is
// deep, and it marshals to JSON, so a persisted context keeps it. Numbers
// rise across all names and are never reused, not even after a Disarm, so a
// stale event can't match a later arming.
type Generations[Name comparable] struct {
	last int
	cur  map[Name]int
}

// Arm makes a new generation the current one for name, and returns it.
func (g *Generations[N]) Arm(name N) int {
	if g.cur == nil {
		g.cur = map[N]int{}
	}
	g.last++
	g.cur[name] = g.last
	return g.last
}

// Disarm leaves no generation current for name, so every event carrying one
// is stale.
func (g *Generations[N]) Disarm(name N) { delete(g.cur, name) }

// Current reports whether gen is the current generation of name.
func (g *Generations[N]) Current(name N, gen int) bool {
	c, ok := g.cur[name]
	return ok && c == gen
}

// Armed reports whether name has a current generation: it was armed, and
// not disarmed since.
func (g *Generations[N]) Armed(name N) bool {
	_, ok := g.cur[name]
	return ok
}

// Gen returns the current generation of name, and false when it's disarmed:
// for an action that puts the generation in an effect it emits, and for tests
// that build the current and the stale form of an event.
func (g *Generations[N]) Gen(name N) (int, bool) {
	c, ok := g.cur[name]
	return c, ok
}

// Clone returns a deep copy.
func (g Generations[N]) Clone() Generations[N] {
	g.cur = maps.Clone(g.cur)
	return g
}

// genJSON is Generations' stored form. The names go in a list, not an
// object's keys, as N needn't be a string.
type genJSON[N comparable] struct {
	Last    int          `json:"last"`
	Current []genName[N] `json:"current"`
}

type genName[N comparable] struct {
	Name N   `json:"name"`
	Gen  int `json:"gen"`
}

// MarshalJSON stores the counter with the current generations, so a context
// persisted and restored after a restart keeps the guarantee that numbers are
// never reused: a stale event from before the restart stays stale.
func (g Generations[N]) MarshalJSON() ([]byte, error) {
	out := genJSON[N]{Last: g.last, Current: make([]genName[N], 0, len(g.cur))}
	for name, gen := range g.cur {
		out.Current = append(out.Current, genName[N]{Name: name, Gen: gen})
	}
	// By generation, so the same value always marshals the same way.
	slices.SortFunc(out.Current, func(a, b genName[N]) int { return cmp.Compare(a.Gen, b.Gen) })
	return json.Marshal(out)
}

// UnmarshalJSON restores what MarshalJSON stored.
func (g *Generations[N]) UnmarshalJSON(data []byte) error {
	var in genJSON[N]
	if err := json.Unmarshal(data, &in); err != nil {
		return fmt.Errorf("statechart: generations: %w", err)
	}
	*g = Generations[N]{last: in.Last}
	for _, c := range in.Current {
		if c.Gen > in.Last {
			return fmt.Errorf("statechart: generations: %v has generation %d, past the last issued, %d", c.Name, c.Gen, in.Last)
		}
		if g.cur == nil {
			g.cur = map[N]int{}
		}
		g.cur[c.Name] = c.Gen
	}
	return nil
}

// Equal reports whether g and o have the same counter and current
// generations. Its fields are unexported, so this is what comparing contexts
// with go-cmp uses.
func (g Generations[N]) Equal(o Generations[N]) bool {
	return g.last == o.last && maps.Equal(g.cur, o.cur)
}
