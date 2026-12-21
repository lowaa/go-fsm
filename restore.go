package statechart

import (
	"errors"
	"fmt"
)

// Restore builds a started machine from a snapshot, without running any entry
// action and without calling the commit hook. It never quietly fixes an
// impossible snapshot: it rejects it, with ErrInvalidSnapshot.
func (d *Definition[S, K, E, C, F]) Restore(c C, snap *Snapshot[S], opts *Options[S, E]) (*Machine[S, K, E, C, F], error) {
	if snap == nil {
		return nil, fmt.Errorf("%w: no snapshot", ErrInvalidSnapshot)
	}
	m := d.New(c, opts)
	active, err := d.configuration(snap.Leaves, d.root)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSnapshot, err)
	}
	records, err := d.restoreRecords(snap.History)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidSnapshot, err)
	}
	m.active, m.records, m.started = active, records, true
	return m, nil
}

// configuration builds the active set from leaves, filling in their
// ancestors up to top, and checks it's legal below top: every active
// composite has exactly one active child, and every active parallel state
// has all its regions.
func (d *Definition[S, K, E, C, F]) configuration(leaves []S, top int) ([]bool, error) {
	if len(leaves) == 0 {
		return nil, errors.New("no active leaves")
	}
	active := make([]bool, len(d.states))
	for _, id := range leaves {
		i, ok := d.index[id]
		switch {
		case !ok:
			return nil, fmt.Errorf("%v isn't a state", id)
		case d.states[i].typ != Leaf:
			return nil, fmt.Errorf("%v is a %s, not a leaf", id, d.states[i].typ)
		case !d.within(i, top):
			return nil, fmt.Errorf("%v isn't inside %v", id, d.states[top].id)
		case active[i]:
			return nil, fmt.Errorf("%v is listed twice", id)
		}
		for s := i; s >= 0 && !active[s]; s = d.states[s].parent {
			active[s] = true
		}
	}
	return active, d.checkActive(active, top)
}

func (d *Definition[S, K, E, C, F]) checkActive(active []bool, top int) error {
	for i, on := range active {
		if !on || !d.within(i, top) {
			continue
		}
		n := d.states[i]
		var count int
		for _, ch := range n.children {
			if active[ch] {
				count++
			}
		}
		switch {
		case n.typ == Composite && count != 1:
			return fmt.Errorf("composite %v has %d active children; two leaves can only be active together in different regions", n.id, count)
		case n.typ == Parallel && count != len(n.children):
			return fmt.Errorf("parallel %v has %d of its %d regions active", n.id, count, len(n.children))
		}
	}
	return nil
}

func (d *Definition[S, K, E, C, F]) restoreRecords(history map[S][]S) (map[int][]int, error) {
	records := map[int][]int{}
	parents := make([]int, 0, len(history))
	for pid := range history {
		p, ok := d.index[pid]
		if !ok {
			return nil, fmt.Errorf("history for %v, which isn't a state", pid)
		}
		parents = append(parents, p)
	}
	// In document order, so a snapshot with several bad records always
	// reports the same one.
	for _, p := range d.byOrder(parents) {
		pid, ids := d.states[p].id, history[d.states[p].id]
		pn := d.states[p]
		if pn.deepH < 0 && pn.shallowH < 0 {
			return nil, fmt.Errorf("history for %v, which has no history state", pid)
		}
		rec, err := d.restoreRecord(p, ids)
		if err != nil {
			return nil, err
		}
		records[p] = rec
	}
	return records, nil
}

func (d *Definition[S, K, E, C, F]) restoreRecord(p int, ids []S) ([]int, error) {
	pn := d.states[p]
	if pn.deepH >= 0 {
		active, err := d.configuration(ids, p)
		if err != nil {
			return nil, fmt.Errorf("deep record for %v: %w", pn.id, err)
		}
		var rec []int
		for i, on := range active {
			if on && d.states[i].typ == Leaf && d.inside(i, p) {
				rec = append(rec, i)
			}
		}
		return rec, nil // in document order, as the scan is
	}
	if len(ids) != 1 {
		return nil, fmt.Errorf("shallow record for %v names %d states; it holds one direct child", pn.id, len(ids))
	}
	i, ok := d.index[ids[0]]
	if !ok || d.states[i].parent != p || d.states[i].typ.pseudo() {
		return nil, fmt.Errorf("shallow record for %v: %v isn't a child state of it", pn.id, ids[0])
	}
	return []int{i}, nil
}
