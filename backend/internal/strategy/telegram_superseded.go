package strategy

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"trading-systemv1/internal/model"
)

// TGSuperseded: a newer call on the same contract took this waiting call's
// place. It is set aside and buys only when the caller replies "Active" or
// a price to it within its arm window.
const TGSuperseded = "SUPERSEDED"

// asideIdx is the index of the call key set aside, -1 without one. The
// caller holds s.mu.
func (s *TelegramSignal) asideIdx(key string) int {
	return slices.IndexFunc(s.aside, func(a TGArm) bool { return a.Call.Key() == key })
}

// supersede sets aside every waiting call on a's contract but a's own. It
// returns the last premium seen by one of them, 0 without one. The caller
// holds s.mu.
func (s *TelegramSignal) supersede(a TGArm) (last int64) {
	var kept []TGArm
	for _, b := range s.arms {
		if b.key() != a.key() || b.Call.Key() == a.Call.Key() {
			kept = append(kept, b)
			continue
		}
		last = b.Last
		s.aside = append(s.aside, b)
		s.event(b.Call.Key(), TGSuperseded, fmt.Sprintf("replaced by call %s on the same contract %s", a.Call.Key(), a.FNOSymbol))
	}
	s.arms = kept
	return last
}

// followAside applies a reply to the call set aside at i: the caller's
// confirmation brings it back and buys as on any waiting call, a cancel
// ends it. The caller holds s.mu.
func (s *TelegramSignal) followAside(i int, f model.TGFollowUp) (*Signal, string, error) {
	a := s.aside[i]
	now := f.ReceivedAt
	if now.IsZero() {
		now = time.Now()
	}
	switch {
	case f.Action.Closes() && !f.Late():
		s.aside = slices.Delete(s.aside, i, i+1)
		s.drop(a, fmt.Sprintf("TG CALLER %s msg=%s", strings.ToUpper(string(f.Action)), f.Key()))
		return nil, "DROPPED", nil
	case f.Action != model.TGActivate:
		return nil, "", fmt.Errorf("call was replaced by a newer one on its contract; only the caller's Active brings it back")
	case now.Sub(a.ArmedAt) > s.cfg.ArmFor:
		s.aside = slices.Delete(s.aside, i, i+1)
		return nil, "", fmt.Errorf("call was replaced and its window of %s is over", s.cfg.ArmFor)
	case s.pos != nil:
		return nil, "", fmt.Errorf("call was replaced and %s is held: one trade at a time", s.pos.Arm.FNOSymbol)
	}
	s.aside = slices.Delete(s.aside, i, i+1)
	// Its own last premium is from before it was set aside.
	a.Last = s.supersede(a)
	a.NeedActive, a.Active, a.Seen, a.AboveSL, a.StopNoted = true, false, a.Last > 0, false, false
	a.ConfirmedEarly = false
	s.arms = append(s.arms, a)
	s.event(a.Call.Key(), TGArmed, "the caller replied to the replaced call")
	return s.activate(false, len(s.arms)-1, f)
}

// IsAside reports whether call key was replaced and may still come back.
func (s *TelegramSignal) IsAside(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asideIdx(key) >= 0
}

// Aside returns the calls set aside, to be saved.
func (s *TelegramSignal) Aside() []TGArm {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.aside)
}

// RestoreAside reinstates the calls set aside before a restart that are
// still inside their arm window.
func (s *TelegramSignal) RestoreAside(arms []TGArm, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range arms {
		if now.Sub(a.ArmedAt) <= s.cfg.ArmFor && s.asideIdx(a.Call.Key()) < 0 {
			s.aside = append(s.aside, a)
		}
	}
}
