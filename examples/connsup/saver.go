package connsup

import (
	"context"
	"fmt"
	"time"

	"github.com/lowaa/go-statechart"
	"github.com/lowaa/go-statechart/chartactor"
)

// saver is the commit hook, which saves the status before the move takes
// effect, and under SaveLater the rewrite of a status it failed to save. Only
// the actor's goroutine touches it: the hook runs inside Fire, and the
// rewrite is a Later, which runs between events. So the two never race, and
// need no lock.
type saver struct {
	cfg *Config
	// saved is the last status the Store accepted.
	saved *Status
	// dirty says the live status hasn't been saved, and rewrite is the
	// rewrite waiting to save it, so each event doesn't start another. A
	// commit that saves stops it, so a status that goes dirty again arms a
	// new rewrite after CommitRetry rather than waiting out the old one.
	dirty   bool
	rewrite *chartactor.Pending
}

// commit compares with the last saved status, not with c.Before: the owner
// may have changed the context between Fires. Under RefuseTheMove a failed
// save fails the commit; under SaveLater it marks the status dirty, and the
// move goes ahead.
func (s *saver) commit(ctx context.Context, c *statechart.Commit[State, Event, *Context]) error {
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
	return fmt.Errorf("save %v: %w", st, err)
}

// clean says the live status is saved, and makes any armed rewrite stale.
func (s *saver) clean() {
	if s.rewrite != nil {
		s.rewrite.Stop()
		s.rewrite = nil
	}
	s.dirty = false
}

// afterEvent arms the rewrite of a dirty status, unless one is armed.
func (s *saver) afterEvent(w *work) {
	if !s.dirty || s.rewrite != nil {
		return
	}
	s.rewriteAfter(w, s.cfg.CommitRetry)
}

// rewriteAfter saves the live status after d, and if the Store is still
// down, tries again after twice as long, up to the backoff cap, but never
// less than CommitRetry. The rewrite isn't an event: the machine never hears
// of it, as saving is the owner's business.
func (s *saver) rewriteAfter(w *work, d time.Duration) {
	var p *chartactor.Pending
	p = w.Later(d, func(ctx context.Context, v statechart.View[State], c *Context, w *work) {
		if s.rewrite != p {
			// A commit saved, and stopped this, after its timer had fired.
			return
		}
		s.rewrite = nil
		st := statusOf(v.Configuration(), c)
		if err := s.cfg.Store.Save(ctx, st); err != nil {
			s.cfg.Logger.Warn("rewrite failed; will try again", "status", st, "err", err)
			s.rewriteAfter(w, min(2*d, max(s.cfg.Policy.BackoffCap, s.cfg.CommitRetry)))
			return
		}
		s.saved = &st
		s.clean()
	})
	s.rewrite = p
}
