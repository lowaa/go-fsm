package connsup

import (
	"context"
	"fmt"
	"time"

	"github.com/lowaa/go-fsm"
)

// saver is the commit hook, which saves the status before the move takes
// effect, and under SaveLater the rewrite of a status it failed to save. Only
// the actor's goroutine touches it: the hook runs inside Fire, and the
// rewrite is a Later, which runs between events. So the two never race, and
// need no lock.
type saver struct {
	cfg *Config
	// report tells the supervisor of a refused move, for its Step.
	report func(ev Event, err error)
	// saved is the last status the Store accepted.
	saved *Status
	// dirty says the live status hasn't been saved, and armed that a rewrite
	// is already waiting, so each event doesn't start another. gen is the
	// armed rewrite's generation: a commit that saves makes it stale, as a
	// Later can't be stopped, so a status that goes dirty again arms a new
	// rewrite after CommitRetry rather than waiting out the old one.
	dirty, armed bool
	gen          int
}

// commit compares with the last saved status, not with c.Before: the owner
// may have changed the context between Fires. Under RefuseTheMove a failed
// save fails the commit; under SaveLater it marks the status dirty, and the
// move goes ahead.
func (s *saver) commit(ctx context.Context, c *fsm.Commit[State, Event, *Context]) error {
	if s.cfg.Store == nil {
		return nil
	}
	st := statusOf(c.To.Leaves, c.After)
	if s.saved != nil && *s.saved == st {
		s.clean()
		return nil
	}
	err := s.cfg.Store.Save(ctx, st)
	switch {
	case err == nil:
		s.saved = &st
		s.clean()
		return nil
	case s.cfg.Saving == SaveLater:
		s.cfg.Logger.Warn("save failed; will rewrite", "status", st, "err", err)
		s.dirty = true
		return nil
	}
	s.cfg.Logger.Warn("move refused; will retry", "status", st, "err", err)
	s.report(c.Event, err)
	return fmt.Errorf("save %v: %w", st, err)
}

// clean says the live status is saved, and makes any armed rewrite stale.
func (s *saver) clean() {
	if s.armed {
		s.gen++
	}
	s.dirty, s.armed = false, false
}

// afterEvent arms the rewrite of a dirty status, unless one is armed.
func (s *saver) afterEvent(w *work) {
	if !s.dirty || s.armed {
		return
	}
	s.armed = true
	s.rewriteAfter(w, s.cfg.CommitRetry, s.gen)
}

// rewriteAfter saves the live status after d, and if the Store is still
// down, tries again after twice as long, up to the backoff cap, but never
// less than CommitRetry. The rewrite isn't an event: the machine never hears
// of it, as saving is the owner's business.
func (s *saver) rewriteAfter(w *work, d time.Duration, gen int) {
	w.Later(d, func(ctx context.Context, v fsm.View[State], c *Context, w *work) {
		if gen != s.gen {
			return // a commit has saved since
		}
		st := statusOf(v.Configuration(), c)
		if err := s.cfg.Store.Save(ctx, st); err != nil {
			s.cfg.Logger.Warn("rewrite failed; will try again", "status", st, "err", err)
			s.rewriteAfter(w, min(2*d, max(s.cfg.Policy.BackoffCap, s.cfg.CommitRetry)), gen)
			return
		}
		s.saved = &st
		s.clean()
	})
}
