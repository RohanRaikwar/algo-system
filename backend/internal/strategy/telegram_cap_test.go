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

// With the cap, the caller's Active buys even with the premium below the
// stop: the stop (and default targets) move to the call's distance from
// the buy price. Before Active the stop never drops the call.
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
	var rebased []string
	s.SetOnEvent(func(_, ev, d string) {
		if ev == TGRebased {
			rebased = append(rebased, d)
		}
	})
	sig, res, err := s.FollowUp(tgFollow(9, model.TGActivate, 0))
	if sig == nil || res != "ENTERED" || err != nil {
		t.Fatalf("Active below the stop: %+v %s %v", sig, res, err)
	}
	// Bought at 99: stop moved 20 below it (the call's 120/100 distance),
	// the caller's own targets kept.
	if p := s.Position(); p.SL != 7900 || sig.StopPaise != 7900 || p.Targets[0] != 14000 || !p.Rebased || len(rebased) != 1 {
		t.Fatalf("rebased position %+v events %q", p, rebased)
	}
	s.FillEntry(SideCall, 9950) // the fill moves them with it
	if p := s.Position(); p.SL != 7950 || p.Entry != 9950 || p.Targets[0] != 14000 {
		t.Fatalf("after fill %+v", p)
	}

	// Default targets move too.
	s = NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true, EntryCapPaise: 100, CallTargets: true})
	def := tgArm()
	def.Call.Targets, def.Call.TargetsDefault = []int64{13000}, true
	if _, err := s.Arm(def); err != nil {
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 11000, time.Minute))
	s.OnTick(tgTick("45001", 9900, 2*time.Minute))
	if sig, res, _ := s.FollowUp(tgFollow(9, model.TGActivate, 0)); sig == nil || res != "ENTERED" {
		t.Fatalf("default targets: %+v %s", sig, res)
	}
	if p := s.Position(); p.SL != 7900 || p.Targets[0] != 10900 || p.Target != 10900 {
		t.Fatalf("default target not moved %+v", p)
	}
	s.FillEntry(SideCall, 9950)
	if p := s.Position(); p.SL != 7950 || p.Targets[0] != 10950 || p.Target != 10950 {
		t.Fatalf("default target after fill %+v", p)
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

// A target touched between two snapshots (the day high rose past it while
// both LTPs are below) still exits there; a day high from before the entry
// does not; level exits carry their level for the executor.
func TestTGDayHighTouchAndExitLevels(t *testing.T) {
	s := NewTelegramSignal("TG_TCI", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute,
		CallTargets: true, Lots: 3, T1ExitLots: 2, LadderTrailPct: 10})
	if _, err := s.Arm(tgArm()); err != nil { // entry 120, SL 100, T 140/160
		t.Fatal(err)
	}
	tick := func(price, high int64, at time.Duration) *Signal {
		tk := tgTick("45001", price, at)
		tk.DayHigh = high
		return s.OnTick(tk)
	}
	tick(11900, 0, time.Minute)
	buy := tick(12000, 0, 2*time.Minute)
	if buy == nil || buy.Action != ActionBuy || buy.StopPaise != 10000 || buy.TargetPaise != 16000 {
		t.Fatalf("buy %+v", buy)
	}
	if sig := tick(13000, 15000, 3*time.Minute); sig != nil { // day high from before the entry
		t.Fatalf("old day high exited: %+v", sig)
	}
	sig := tick(13000, 15000, 4*time.Minute) // no rise
	if sig != nil {
		t.Fatalf("no rise exited: %+v", sig)
	}
	// LTP 13000 both times, but the day high moved 15000 → 15100: a trade
	// at 15100 happened in between, past T1.
	sig = tick(13000, 15100, 5*time.Minute)
	if sig == nil || sig.ExitLots != 2 || sig.ExitAtPaise != 14000 || sig.ExitKind != ExitAtTarget {
		t.Fatalf("T1 touch %+v", sig)
	}
	if p := s.Position(); p.SL != 12000 {
		t.Fatalf("stop not to entry after T1: %+v", p)
	}
	sig = tick(11950, 15100, 6*time.Minute)
	if sig == nil || sig.Action != ActionExit || sig.ExitAtPaise != 12000 || sig.ExitKind != ExitAtStop {
		t.Fatalf("raised stop exit %+v", sig)
	}
}

// set_targets gives a waiting call or an open trade the LLM's targets.
func TestTGSetTargets(t *testing.T) {
	newS := func() *TelegramSignal {
		return NewTelegramSignal("TG_X", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute,
			WaitActive: true, EntryCapPaise: 1000, CallTargets: true, Lots: 3, T1ExitLots: 2})
	}
	set := func(targets ...int64) model.TGFollowUp {
		f := tgFollow(9, model.TGSetTargets, 0)
		f.Targets = targets
		return f
	}
	def := tgArm() // entry 120
	def.Call.Targets, def.Call.TargetsDefault = []int64{13000}, true

	// Waiting: the call takes them, an Active then trades them.
	s := newS()
	if _, err := s.Arm(def); err != nil {
		t.Fatal(err)
	}
	if _, res, err := s.FollowUp(set(13000, 16000)); err != nil || res != TGTargetsSet {
		t.Fatalf("waiting: %s %v", res, err)
	}
	if a := s.Arms()[0]; len(a.Call.Targets) != 2 || a.Call.TargetsDefault {
		t.Fatalf("arm %+v", a.Call)
	}
	sig, _, _ := s.FollowUp(tgFollow(9, model.TGActivate, 0))
	if p := s.Position(); p.Target != 13000 || len(p.Targets) != 2 || sig.TargetPaise != 16000 {
		t.Fatalf("bought %+v sig target %d", p, sig.TargetPaise)
	}

	// Bought late (fill 127): T1 keeps the late shift.
	s = newS()
	s.Arm(def)
	s.FollowUp(tgFollow(9, model.TGActivate, 0))
	s.FillEntry(SideCall, 12700)
	if _, res, err := s.FollowUp(set(14000, 16000)); err != nil || res != TGTargetsSet {
		t.Fatalf("held: %s %v", res, err)
	}
	if p := s.Position(); p.Targets[0] != 14700 || p.Targets[1] != 16000 || p.Target != 14700 {
		t.Fatalf("held targets %+v", p)
	}

	// Targets at or below the entry are refused.
	if _, _, err := s.FollowUp(set(11000)); err == nil {
		t.Fatal("target below entry taken")
	}
}
