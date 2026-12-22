package strategy

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Dec 22 #5847: the entry order rested above its limit and never filled,
// but the target tick was booked as a sale and the stop raised.
func TestTGUnfilledEntryIsNoTrade(t *testing.T) {
	newS := func(t *testing.T) (*TelegramSignal, *[]string) {
		s := NewTelegramSignal("TG_X", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 90 * time.Minute,
			EntryCapPaise: 500, CallTargets: true, Lots: 3, T1ExitLots: 2, LadderTrailPct: 10, Trail: true, TrailStepPaise: 100})
		var evs []string
		s.SetOnEvent(func(_, ev, d string) { evs = append(evs, ev+" "+d) })
		if _, err := s.Arm(tgArm()); err != nil { // entry 120, SL 100, T 140/160
			t.Fatal(err)
		}
		buy := s.OnTick(tgTick("45001", 13500, time.Minute)) // above the 125 limit
		if buy == nil || buy.EntryLimitPaise != 12500 || buy.CallKey != tgArm().Call.Key() {
			t.Fatalf("buy %+v", buy)
		}
		return s, &evs
	}
	has := func(evs []string, prefix string) bool {
		for _, e := range evs {
			if strings.HasPrefix(e, prefix) {
				return true
			}
		}
		return false
	}

	s, evs := newS(t)
	sig := s.OnTick(tgTick("45001", 14100, 2*time.Minute))
	if sig == nil || sig.Action != ActionExit || sig.ExitLots != 0 || sig.CallKey != tgArm().Call.Key() {
		t.Fatalf("the order must still be withdrawn: %+v", sig)
	}
	if !has(*evs, "ENTRY_REFUSED not filled: TG TARGET") || has(*evs, "EXIT") || has(*evs, TGSLRaised) || has(*evs, TGPartialExit) {
		t.Fatalf("events %q", *evs)
	}

	for name, exit := range map[string]func(*TelegramSignal){
		"EOD":    func(s *TelegramSignal) { s.ForceExitAll("EOD") },
		"manual": func(s *TelegramSignal) { s.ExitRequested(SideCall, "", "MANUAL EXIT") },
		"caller": func(s *TelegramSignal) { s.FollowUp(tgFollow(9, model.TGExit, 0)) },
		"stop":   func(s *TelegramSignal) { s.OnTick(tgTick("45001", 9900, 2*time.Minute)) },
	} {
		s, evs := newS(t)
		exit(s)
		if s.Position() != nil || !has(*evs, "ENTRY_REFUSED not filled") || has(*evs, "EXIT") {
			t.Fatalf("%s: %q", name, *evs)
		}
	}

	// Filled: a trade. The run before the fill does not raise its stop.
	s, evs = newS(t)
	s.FillEntry(SideCall, 12500)
	if p := s.Position(); p.Resting || p.Best != 12500 {
		t.Fatalf("filled %+v", p)
	}
	if sig := s.OnTick(tgTick("45001", 14100, 2*time.Minute)); sig == nil || sig.ExitLots != 2 {
		t.Fatalf("T1 %+v", sig)
	}
	s.OnTick(tgTick("45001", 9900, 3*time.Minute))
	if !has(*evs, TGPartialExit) || !has(*evs, "EXIT") || has(*evs, "ENTRY_REFUSED") {
		t.Fatalf("events %q", *evs)
	}
}
