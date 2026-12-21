package statechart

import (
	"fmt"
	"slices"
)

// Complete fills in a partial snapshot: every composite, and every region of
// a parallel state, that has no active leaf gets its default entry, worked
// out as Start would but with no action run. A deep history record is filled
// in the same way, inside its parent, and comes back in document order, so a
// snapshot saved before a region was added completes whole. A shallow record
// names one child, so is kept as given. The records are then checked as Restore checks them. It errors,
// wrapping ErrInvalidSnapshot, on what it can't complete: an unknown state, a
// state that isn't a leaf, two leaves in one composite, or a bad record.
// The result is for Restore, which stays strict.
func (d *Definition[S, K, E, C, F]) Complete(snap *Snapshot[S]) (*Snapshot[S], error) {
	if snap == nil {
		return nil, fmt.Errorf("%w: no snapshot", ErrInvalidSnapshot)
	}
	leaves, err := d.fill(snap.Leaves, d.root)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSnapshot, err)
	}
	out := &Snapshot[S]{Leaves: leaves, History: map[S][]S{}}
	var deep []int
	for pid, rec := range snap.History {
		out.History[pid] = slices.Clone(rec)
		// An unknown parent, or an empty record, has no region to fill:
		// it's left for the check below to reject, as Restore would.
		if p, ok := d.index[pid]; ok && d.states[p].deepH >= 0 && len(rec) > 0 {
			deep = append(deep, p)
		}
	}
	// In document order, so a snapshot with several bad records always
	// reports the same one.
	for _, p := range d.byOrder(deep) {
		pid := d.states[p].id
		if err := d.allWithin(snap.History[pid], p); err != nil {
			return nil, fmt.Errorf("%w: deep record for %v: %w", ErrInvalidSnapshot, pid, err)
		}
		if out.History[pid], err = d.fill(snap.History[pid], p); err != nil {
			return nil, fmt.Errorf("%w: deep record for %v: %w", ErrInvalidSnapshot, pid, err)
		}
	}
	// The result is checked as Restore would check it, so it always
	// restores.
	if _, err := d.restoreRecords(out.History); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSnapshot, err)
	}
	return out, nil
}

// allWithin rejects a known state outside top before fill sees it, which
// would report the clash it makes above top rather than where it is.
func (d *Definition[S, K, E, C, F]) allWithin(ids []S, top int) error {
	for _, id := range ids {
		if i, ok := d.index[id]; ok && !d.within(i, top) {
			return fmt.Errorf("%v isn't inside %v", id, d.states[top].id)
		}
	}
	return nil
}

// fill returns leaves with the default entry of every composite and region
// at or below top that has none active, in document order.
func (d *Definition[S, K, E, C, F]) fill(given []S, top int) ([]S, error) {
	e := newEntry(d, nil)
	if err := d.seed(e, given); err != nil {
		return nil, err
	}
	e.add(top)
	// Document order, so a composite is filled before the states inside what
	// it adds are looked at. descend completes whatever it adds.
	for _, i := range d.byOrder(slices.Clone(e.list)) {
		n := d.states[i]
		if !d.within(i, top) {
			continue
		}
		switch n.typ {
		case Composite:
			if !slices.ContainsFunc(n.children, func(c int) bool { return e.set[c] }) {
				e.descend(n.initial)
			}
		case Parallel:
			e.enterRegions(i)
		case Leaf, Choice, DeepHistory, ShallowHistory:
		}
	}
	var leaves []S
	for _, i := range e.order() {
		if d.states[i].typ == Leaf {
			leaves = append(leaves, d.states[i].id)
		}
	}
	return leaves, nil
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
