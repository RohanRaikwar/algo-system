package strategy

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// With EntryCapPaise the Active entry carries the exchange order: trigger
// = the call's entry, limit = entry + cap, expiry = the arm window. A
// premium past the old chase limit still buys (LIMIT at the cap), and the
// fill corrects the entry.
func TestTGEntryCap(t *testing.T) {
	s := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 15 * time.Minute,
		WaitActive: true, EntryCapPaise: 100, TargetPct: 40})
	if _, err := s.Arm(tgArm()); err != nil {
		t.Fatal(err)
	}
	var active string
	s.SetOnEvent(func(_, ev, d string) {
		if ev == "ACTIVE" {
			active = d
		}
	})
	s.OnTick(tgTick("45001", 13000, time.Minute)) // 8% above 120: old chase limit would drop it
	sig, res, err := s.FollowUp(tgFollow(9, model.TGActivate, 0))
	if active != "caller 1:50 premium=13000 limit=12100" {
		t.Fatalf("ACTIVE detail %q", active)
	}
	if err != nil || res != "ENTERED" || sig == nil {
		t.Fatalf("active: %+v %s %v", sig, res, err)
	}
	if sig.EntryTriggerPaise != 0 || sig.EntryLimitPaise != 12100 || !sig.EntryExpiresAt.Equal(tgT0.Add(15*time.Minute)) {
		t.Fatalf("entry order %d/%d/%v", sig.EntryTriggerPaise, sig.EntryLimitPaise, sig.EntryExpiresAt)
	}
	if p := s.Position(); p == nil || p.Entry != 12000 || p.Target != 16800 {
		t.Fatalf("provisional position %+v", p)
	}
	s.FillEntry(SideCall, 12050)
	if p := s.Position(); p.Entry != 12050 || p.Target != 16870 {
		t.Fatalf("filled position %+v", p)
	}
	s.CancelEntry(SideCall, "resting BUY unfilled")
	if s.Position() != nil {
		t.Fatal("position kept after the entry dropped")
	}
}

// On Active the buy goes out in the same step, never waiting for our
// premium feed: no tick seen yet, or a premium under the stop.
func TestTGEntryCapActiveNoWait(t *testing.T) {
	newCap := func(t *testing.T) *TelegramSignal {
		s := NewTelegramSignal("TG_TCI", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true, EntryCapPaise: 100})
		if _, err := s.Arm(tgArm()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	active := tgFollow(9, model.TGActivate, 0)

	s := newCap(t)
	sig, res, err := s.FollowUp(active)
	if err != nil || res != "ENTERED" || sig == nil || sig.Price != 12000 || sig.EntryTriggerPaise != 0 || sig.EntryLimitPaise != 12100 {
		t.Fatalf("no premium seen: %+v %s %v", sig, res, err)
	}

	s = newCap(t)
	s.OnTick(tgTick("45001", 9500, time.Minute)) // under the stop 100, never above it
	sig, res, err = s.FollowUp(active)
	if err != nil || res != "ENTERED" || sig == nil || sig.Price != 9500 {
		t.Fatalf("premium under stop: %+v %s %v", sig, res, err)
	}

	// A price strategy keeps the exchange trigger.
	p := NewTelegramSignal("", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, EntryCapPaise: 100})
	if _, err := p.Arm(tgArm()); err != nil {
		t.Fatal(err)
	}
	if sig := p.OnTick(tgTick("45001", 12050, time.Minute)); sig == nil || sig.EntryTriggerPaise != 12000 || sig.EntryLimitPaise != 12100 {
		t.Fatalf("price entry %+v", sig)
	}
}

// Caller edits the call to another strike after Active, before our entry
// filled: the entry is exited (resting order cancelled) and the edited
// call waits for a new Active. After the fill, the same edit is ignored.
func TestTGEditBeforeAndAfterFill(t *testing.T) {
	newActive := func(t *testing.T) *TelegramSignal {
		s := NewTelegramSignal("TG_TCI", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true, EntryCapPaise: 100})
		if _, err := s.Arm(tgArm()); err != nil {
			t.Fatal(err)
		}
		if sig, _, err := s.FollowUp(tgFollow(9, model.TGActivate, 0)); err != nil || sig == nil {
			t.Fatalf("active: %v", err)
		}
		return s
	}
	edit := tgArm()
	edit.Call.Edited, edit.Call.Strike = true, 24600
	edit.FNOToken, edit.FNOSymbol = "45002", "NIFTY28OCT2624600CE"

	s := newActive(t)
	sig := s.ReplaceResting(edit)
	if sig == nil || sig.Action != ActionExit || sig.FNOToken != "45001" {
		t.Fatalf("replace signal %+v", sig)
	}
	if s.Position() != nil || len(s.Arms()) != 1 || s.Arms()[0].FNOToken != "45002" || s.Arms()[0].Active {
		t.Fatalf("after replace: pos %+v arms %+v", s.Position(), s.Arms())
	}

	// Only the stop changed: not a replace.
	s = newActive(t)
	slOnly := tgArm()
	slOnly.Call.Edited, slOnly.Call.SLPaise = true, 10500
	if s.ReplaceResting(slOnly) != nil {
		t.Fatal("stop-only edit replaced the entry")
	}

	// Filled: kept, edit ignored with a reason.
	s = newActive(t)
	s.FillEntry(SideCall, 12050)
	if s.ReplaceResting(edit) != nil {
		t.Fatal("filled entry replaced")
	}
	res, err := s.Arm(edit)
	if res != TGEditIgnored || err == nil || s.Position() == nil {
		t.Fatalf("held edit: %s %v", res, err)
	}
}

// With the cap, Active while the premium sits at the stop (after being
// above it) is refused: before Active the stop no longer drops the call.
func TestTGEntryCapActiveAtStop(t *testing.T) {
	s := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true, EntryCapPaise: 100})
	if _, err := s.Arm(tgArm()); err != nil { // trigger 120, SL 100
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 11000, time.Minute))
	s.OnTick(tgTick("45001", 9900, 2*time.Minute))
	if len(s.Arms()) != 1 {
		t.Fatal("dropped on the stop before Active")
	}
	if sig, res, err := s.FollowUp(tgFollow(9, model.TGActivate, 0)); sig != nil || res != "DROPPED" || err != nil || len(s.Arms()) != 0 || s.Position() != nil {
		t.Fatalf("Active at the stop: %+v %s %v", sig, res, err)
	}

	// Back above the stop before Active: buys as usual.
	s = NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true, EntryCapPaise: 100})
	if _, err := s.Arm(tgArm()); err != nil {
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 11000, time.Minute))
	s.OnTick(tgTick("45001", 9900, 2*time.Minute))
	s.OnTick(tgTick("45001", 10500, 3*time.Minute))
	if sig, res, _ := s.FollowUp(tgFollow(9, model.TGActivate, 0)); sig == nil || res != "ENTERED" {
		t.Fatalf("Active above the stop: %+v %s", sig, res)
	}
}

// A fill above the call's entry moves the stop and T1 up by what we paid
// extra, once; T1 never passes T2; a fill at or below the entry changes
// nothing.
func TestTGLateFillShiftsStopAndT1(t *testing.T) {
	enter := func(t *testing.T, a TGArm) (*TelegramSignal, *[]string) {
		s := NewTelegramSignal("TG_TCI", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true,
			EntryCapPaise: 1000, CallTargets: true, Lots: 3, T1ExitLots: 2})
		var evs []string
		s.SetOnEvent(func(_, ev, d string) {
			if ev == TGLateFill {
				evs = append(evs, d)
			}
		})
		if _, err := s.Arm(a); err != nil {
			t.Fatal(err)
		}
		if sig, _, err := s.FollowUp(tgFollow(9, model.TGActivate, 0)); err != nil || sig == nil {
			t.Fatalf("active: %v", err)
		}
		return s, &evs
	}

	s, evs := enter(t, tgArm()) // entry 120, SL 100, T 140/160
	s.FillEntry(SideCall, 12700)
	p := s.Position()
	if p.Entry != 12700 || p.SL != 10700 || p.Targets[0] != 14700 || p.Target != 14700 || p.Targets[1] != 16000 || !p.LateApplied {
		t.Fatalf("late fill %+v", p)
	}
	if len(*evs) != 1 || (*evs)[0] != "fill 12700 is 700 above entry 12000: stop 10000→10700, T1 14000→14700" {
		t.Fatalf("events %q", *evs)
	}
	s.FillEntry(SideCall, 12700) // a second report does not shift again
	if p := s.Position(); p.SL != 10700 || p.Targets[0] != 14700 || len(*evs) != 1 {
		t.Fatalf("shifted twice %+v", p)
	}

	// T1 capped at T2.
	close := tgArm()
	close.Call.Targets = []int64{12500, 13000}
	s, _ = enter(t, close)
	s.FillEntry(SideCall, 12800)
	if p := s.Position(); p.Targets[0] != 13000 || p.SL != 10800 {
		t.Fatalf("T1 past T2 %+v", p)
	}

	// At or below the entry: nothing moves.
	s, evs = enter(t, tgArm())
	s.FillEntry(SideCall, 11950)
	if p := s.Position(); p.SL != 10000 || p.Targets[0] != 14000 || p.LateApplied || len(*evs) != 0 {
		t.Fatalf("early fill shifted %+v", p)
	}
}
