package rollout

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/lowaa/go-fsm"
)

// RowVersion is the version of the rows this package writes. Version 1 rows
// were written before the Approval region existed, so their snapshots have no
// leaf in it.
//
// A context field that a later version adds reads as its zero value from an
// older row, so each must be safe at zero: no approvals means the current
// step waits for one, and attempts from 0 are passed by the work Recover asks
// for. A change that can't be read that way needs a new version.
const RowVersion = 2

const approvalVersion = 2

// Row is one microstep of the audit log: the move, the notes the actions
// added, and the snapshot and context to restart from. It saves as JSON, with
// states by name.
type Row struct {
	Version int
	// Event is the event's kind, or "start" for the machine's start.
	Event string
	// Taken is the transitions, each with the choice branches it took and
	// where it landed.
	Taken []string
	// Traffic and Health are the notes of those regions: why the Advance and
	// Judge choices went the way they did. Notes is the rest.
	Traffic, Health, Notes []string
	Snapshot               *Snapshot
	Context                *Context
}

// ErrRow wraps a row that can't be restored from.
var ErrRow = errors.New("rollout: bad audit row")

// auditor is the commit hook, which appends a row before the move takes
// effect. A row the store refuses refuses the move: the actor holds the event
// and retries it, so the log never misses a move the controller made.
type auditor struct {
	store AuditStore
	log   *slog.Logger
}

func (a *auditor) commit(ctx context.Context, c *fsm.Commit[State, Event, *Context]) error {
	row := rowOf(c)
	if err := a.store.Append(ctx, row); err != nil {
		a.log.Warn("audit row refused; will retry", "event", row.Event, "err", err)
		return fmt.Errorf("audit %s: %w", row.Event, err)
	}
	return nil
}

// rowOf maps a commit to its row. The hook must not keep the contexts, as
// After becomes the live one, so the row has a clone.
func rowOf(c *fsm.Commit[State, Event, *Context]) *Row {
	row := &Row{Version: RowVersion, Event: "start", Snapshot: c.To, Context: c.After.Clone()}
	if !c.Start {
		row.Event = c.Event.Kind().String()
	}
	for _, t := range c.Taken {
		row.Taken = append(row.Taken, takenString(&t))
	}
	for _, n := range c.Notes {
		switch n.Region {
		case Traffic:
			row.Traffic = append(row.Traffic, n.Text)
		case Health:
			row.Health = append(row.Health, n.Text)
		default:
			row.Notes = append(row.Notes, n.Text)
		}
	}
	return row
}

type takenT = fsm.Taken[State]

func takenString(t *takenT) string {
	var b strings.Builder
	b.WriteString(t.Name)
	if len(t.Branches) > 0 {
		b.WriteString(" [" + strings.Join(t.Branches, ", ") + "]")
	}
	if t.To != 0 && !strings.HasSuffix(t.Name, t.To.String()) {
		b.WriteString(" -> " + t.To.String())
	}
	return b.String()
}

// restore builds a machine from a row. A row from before the Approval region
// existed is completed first, which is deliberate and visible: Restore itself
// stays strict, and rejects a current row that is missing a region.
func restore(def *Definition, row *Row, opts *fsm.Options[State, Event]) (*Machine, error) {
	switch {
	case row.Version < 1 || row.Version > RowVersion:
		// 0 is a row with no version at all, and a later one was written by
		// a version this one can't know how to read.
		return nil, fmt.Errorf("%w: version %d, not 1 to %d", ErrRow, row.Version, RowVersion)
	case row.Snapshot == nil || row.Context == nil:
		return nil, fmt.Errorf("%w: no snapshot or context", ErrRow)
	}
	snap := row.Snapshot
	if row.Version < approvalVersion {
		var err error
		if snap, err = complete(def, snap); err != nil {
			return nil, fmt.Errorf("%w: version %d: %w", ErrRow, row.Version, err)
		}
	}
	m, err := def.Restore(row.Context.Clone(), snap, opts)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRow, err)
	}
	return m, nil
}

// complete fills in the regions an older snapshot lacks: its leaves, and the
// records of its deep history. Complete keeps history records as given, and
// rejects one that is missing a region as Restore does, so each record is
// completed as a configuration of its own first.
func complete(def *Definition, snap *Snapshot) (*Snapshot, error) {
	full := &Snapshot{Leaves: snap.Leaves, History: map[State][]State{}}
	for parent, rec := range snap.History {
		c, err := def.Complete(&Snapshot{Leaves: rec})
		if err != nil {
			return nil, fmt.Errorf("history of %v: %w", parent, err)
		}
		full.History[parent] = c.Leaves
	}
	return def.Complete(full)
}
