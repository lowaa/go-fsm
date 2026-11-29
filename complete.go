package fsm

import (
	"fmt"
	"slices"
)

// Complete fills in a partial snapshot: every composite, and every region of
// a parallel state, that has no active leaf gets its default entry, worked
// out as Start would but with no action run. History records are kept as
// given, once checked as Restore checks them. It errors, wrapping
// ErrInvalidSnapshot, on leaves it can't complete: an unknown state, a state
// that isn't a leaf, or two leaves in one composite.
// The result is for Restore, which stays strict.
func (d *Definition[S, K, E, C, F]) Complete(snap *Snapshot[S]) (*Snapshot[S], error) {
	if snap == nil {
		return nil, fmt.Errorf("%w: no snapshot", ErrInvalidSnapshot)
	}
	e := newEntry(d, nil)
	if err := d.seed(e, snap.Leaves); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSnapshot, err)
	}
	e.add(d.root)
	// Document order, so a composite is filled before the states inside what
	// it adds are looked at. descend completes whatever it adds.
	for _, i := range d.byOrder(slices.Clone(e.list)) {
		n := d.states[i]
		switch n.typ {
		case Composite:
			if !slices.ContainsFunc(n.children, func(c int) bool { return e.set[c] }) {
				e.descend(n.initial)
			}
		case Parallel:
			for _, c := range n.children {
				if !e.any(c) {
					e.descend(c)
				}
			}
		case Leaf, Choice, DeepHistory, ShallowHistory:
		}
	}
	var leaves []S
	for _, i := range e.order() {
		if d.states[i].typ == Leaf {
			leaves = append(leaves, d.states[i].id)
		}
	}
	// The records are kept as given, but checked as Restore would, so the
	// result always restores.
	if _, err := d.restoreRecords(snap.History); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSnapshot, err)
	}
	out := &Snapshot[S]{Leaves: leaves, History: map[S][]S{}}
	for p, rec := range snap.History {
		out.History[p] = slices.Clone(rec)
	}
	return out, nil
}

// seed enters the leaves and their ancestors, rejecting what can't be
// completed.
func (d *Definition[S, K, E, C, F]) seed(e *entry[S, K, E, C, F], leaves []S) error {
	for _, id := range leaves {
		i, ok := d.index[id]
		switch {
		case !ok:
			return fmt.Errorf("%v isn't a state", id)
		case d.states[i].typ != Leaf:
			return fmt.Errorf("%v is a %s, not a leaf", id, d.states[i].typ)
		case e.set[i]:
			return fmt.Errorf("%v is listed twice", id)
		}
		for s := i; s >= 0; s = d.states[s].parent {
			if p := d.states[s].parent; p >= 0 && d.states[p].typ == Composite && !e.set[s] {
				for _, sib := range d.states[p].children {
					if e.set[sib] {
						return fmt.Errorf("composite %v has two active children, %v and %v; two leaves can only be active together in different regions", d.states[p].id, d.states[sib].id, d.states[s].id)
					}
				}
			}
			e.add(s)
		}
	}
	return nil
}

// LeafIn returns the single active leaf inside region. ok is false when
// there's none, when there's more than one (region holds parallel regions),
// or when region isn't a state.
func (d *Definition[S, K, E, C, F]) LeafIn(snap *Snapshot[S], region S) (S, bool) {
	var zero S
	r, ok := d.index[region]
	if !ok || snap == nil {
		return zero, false
	}
	var found S
	var count int
	for _, id := range snap.Leaves {
		if i, ok := d.index[id]; ok && d.within(i, r) {
			found = id
			count++
		}
	}
	if count != 1 {
		return zero, false
	}
	return found, true
}
