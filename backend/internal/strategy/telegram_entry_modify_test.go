package strategy

import (
	"slices"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Call 5763: entry 235, SL 225, default targets 245/270/300; the caller
// replies "Entry modify 215 / TG 225/250/280" before Active. The call
// takes entry 215, stop 205 (same 10 points of risk) and the caller's
// targets, 225 first; Active at 217.65 then buys with no rebase.
func TestTGEntryModifyBeforeActive(t *testing.T) {
	s := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 90 * time.Minute, WaitActive: true, EntryCapPaise: 500, CallTargets: true, ExitAllAtT1: true, Lots: 3})
	a := tgArm()
	a.Call.TriggerPaise, a.Call.SLPaise, a.Call.Targets, a.Call.TargetsDefault = 23500, 22500, []int64{24500, 27000, 30000}, true
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	var events []string
	s.SetOnEvent(func(_, ev, d string) { events = append(events, ev+": "+d) })
	s.OnTick(tgTick("45001", 22425, time.Minute))

	f := tgFollow(9, model.TGModifyEntry, 0)
	f.NewEntryPaise, f.Targets = 21500, []int64{22500, 25000, 28000}
	sig, res, err := s.FollowUp(f)
	if sig != nil || err != nil || res != TGEntryModified+"+"+TGTargetsSet {
		t.Fatalf("modify: %+v %s %v", sig, res, err)
	}
	c := s.Arms()[0].Call
	if c.TriggerPaise != 21500 || c.SLPaise != 20500 || !slices.Equal(c.Targets, []int64{22500, 25000, 28000}) || c.TargetsDefault {
		t.Fatalf("call after modify %+v", c)
	}
	if i := slices.IndexFunc(events, func(e string) bool { return strings.HasPrefix(e, TGEntryModified) }); i < 0 || !strings.Contains(events[i], "entry 23500→21500, stop 22500→20500") {
		t.Fatalf("events %q", events)
	}

	s.OnTick(tgTick("45001", 21765, 12*time.Minute))
	sig, res, err = s.FollowUp(tgFollow(9, model.TGActivate, 0))
	if sig == nil || res != "ENTERED" || err != nil {
		t.Fatalf("Active: %+v %s %v", sig, res, err)
	}
	p := s.Position()
	if p.SL != 20500 || p.Rebased || p.Targets[0] != 22500 || sig.TargetPaise == 0 || sig.EntryLimitPaise != 22000 {
		t.Fatalf("position %+v signal %+v", p, sig)
	}
}

// Without targets in the message, default targets move with the entry.
func TestTGEntryModifyMovesDefaultTargets(t *testing.T) {
	s := newTG(t)
	s.arms[0].Call.TargetsDefault = true // 140/160
	f := tgFollow(9, model.TGModifyEntry, 0)
	f.NewEntryPaise = 11000
	if _, res, err := s.FollowUp(f); err != nil || res != TGEntryModified {
		t.Fatalf("%s %v", res, err)
	}
	if c := s.Arms()[0].Call; c.TriggerPaise != 11000 || c.SLPaise != 9000 || !slices.Equal(c.Targets, []int64{13000, 15000}) {
		t.Fatalf("call %+v", c)
	}
}

// A raised entry drops caller targets at or below it, and a held trade
// keeps its levels.
func TestTGEntryModifyRaisedAndHeld(t *testing.T) {
	s := newTG(t) // 120 / 100, caller targets 140/160
	s.OnTick(tgTick("45001", 11000, time.Minute))
	f := tgFollow(9, model.TGModifyEntry, 0)
	f.NewEntryPaise = 15000
	if _, _, err := s.FollowUp(f); err != nil {
		t.Fatal(err)
	}
	a := s.Arms()[0]
	if a.Call.SLPaise != 13000 || !slices.Equal(a.Call.Targets, []int64{16000}) || a.AboveSL {
		t.Fatalf("raised %+v", a)
	}

	s = newTG(t)
	s.OnTick(tgTick("45001", 12100, time.Minute)) // bought
	f.NewEntryPaise = 11000
	if _, _, err := s.FollowUp(f); err == nil || s.Position().SL != 10000 {
		t.Fatalf("held: %v %+v", err, s.Position())
	}
}
