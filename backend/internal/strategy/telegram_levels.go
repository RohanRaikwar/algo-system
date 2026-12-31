package strategy

import (
	"fmt"
	"time"

	"trading-systemv1/internal/model"
)

// A channel can require the caller's own stop loss and/or target (dashboard
// channel settings). A call that runs on our default for a required level
// ("SL VIP") is armed but not bought: neither the price nor the caller's
// Active buys it until the caller posts the level (a reply, or an edit of
// the call). An Active that comes first is remembered (TGArm.ConfirmedEarly).

const (
	// TGLevelsMissing: a waiting call lacks a level its channel needs.
	TGLevelsMissing = "LEVELS_MISSING"
	// TGLevelsReady: the caller gave the last missing level.
	TGLevelsReady = "LEVELS_READY"
)

// SetNeedLevels sets which levels the caller must give (dashboard channel
// settings). Waiting calls follow the new rule: a confirmed one that lacks
// nothing any more buys on its next price. An open trade is not touched.
func (s *TelegramSignal) SetNeedLevels(sl, target bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := make([]string, len(s.arms))
	for i, a := range s.arms {
		before[i] = s.missingLevels(a.Call)
	}
	s.cfg.NeedSL, s.cfg.NeedTarget = sl, target
	for i, a := range s.arms {
		if m := s.missingLevels(a.Call); m != "" && m != before[i] {
			s.event(a.Call.Key(), TGLevelsMissing, WaitingForLevels(m))
		}
	}
}

// NeedLevels reports which levels the caller must give (SetNeedLevels).
func (s *TelegramSignal) NeedLevels() (sl, target bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.NeedSL, s.cfg.NeedTarget
}

// MissingLevels names the levels the waiting call key still needs from the
// caller, "" for none.
func (s *TelegramSignal) MissingLevels(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.waitingIdx(key); i >= 0 {
		return s.missingLevels(s.arms[i].Call)
	}
	return ""
}

func (s *TelegramSignal) missingLevels(c model.TGSignal) string {
	sl, target := s.cfg.NeedSL && c.SLDefault, s.cfg.NeedTarget && c.TargetsDefault
	switch {
	case sl && target:
		return "stop loss and target"
	case sl:
		return "stop loss"
	case target:
		return "target"
	}
	return ""
}

// WaitingForLevels is the LEVELS_MISSING detail for the missing levels.
func WaitingForLevels(missing string) string { return "waiting for the caller's " + missing }

// holdForLevels keeps a confirmed call that lacks a level from buying, and
// remembers the confirmation. The caller holds s.mu.
func (a *TGArm) holdForLevels() {
	if a.Active || !a.PriceBy.IsZero() {
		a.Active, a.PriceBy, a.ConfirmedEarly = false, time.Time{}, true
	}
}

// levelsChanged follows a change of the waiting call at i, which lacked
// before: with every level given, a call confirmed earlier buys now, like on
// the caller's Active. at is the time of the caller's post. ok is false when
// nothing was bought or dropped here. The caller holds s.mu.
func (s *TelegramSignal) levelsChanged(i int, before string, at time.Time, lagMS int64) (sig *Signal, res string, ok bool) {
	a := &s.arms[i]
	missing := s.missingLevels(a.Call)
	switch {
	case before == "" || missing == before:
		return nil, "", false
	case missing != "":
		s.event(a.Call.Key(), TGLevelsMissing, WaitingForLevels(missing))
		return nil, "", false
	}
	s.event(a.Call.Key(), TGLevelsReady, fmt.Sprintf("stop %d targets %v", a.Call.SLPaise, a.Call.Targets))
	if !a.ConfirmedEarly {
		return nil, "", false
	}
	sig, res = s.confirm(i, "confirmed earlier, levels given", at, lagMS)
	return sig, res, true
}
