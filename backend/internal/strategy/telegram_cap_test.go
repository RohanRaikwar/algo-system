package strategy

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// With EntryCapPaise the Active entry carries the exchange order: trigger
// = the call's entry, limit = entry + cap, expiry = the arm window. A
// premium within the cap buys (LIMIT at the cap), and the fill corrects
// the entry.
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
	s.OnTick(tgTick("45001", 12080, time.Minute)) // within the cap (120 + 1)
	sig, res, err := s.FollowUp(tgFollow(9, model.TGActivate, 0))
	if active != "caller 1:50 premium=12080 limit=12100" {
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

// On Active the buy goes out in the same step, also with a premium under
// the stop. With no price of the contract yet it waits TGPriceWait for one,
// then buys all the same (BuyUnpriced), once.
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
	if err != nil || res != "ACTIVE" || sig != nil || !s.AwaitsPrice("1:9") {
		t.Fatalf("no premium seen: %+v %s %v", sig, res, err)
	}
	sig = s.BuyUnpriced("1:9", tgT0)
	if s.BuyUnpriced("1:9", tgT0) != nil || s.AwaitsPrice("1:9") {
		t.Fatal("bought twice")
	}
	if sig == nil || sig.Price != 12000 || sig.EntryTriggerPaise != 0 || sig.EntryLimitPaise != 12100 {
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
		s.OnTick(tgTick("45001", 12000, time.Second))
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

// A fill above the call's entry moves nothing: the stop and the targets
// stay the caller's. It is reported once.
func TestTGLateFillKeepsLevels(t *testing.T) {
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
		s.OnTick(tgTick("45001", 12000, time.Second))
		if sig, _, err := s.FollowUp(tgFollow(9, model.TGActivate, 0)); err != nil || sig == nil {
			t.Fatalf("active: %v", err)
		}
		return s, &evs
	}

	s, evs := enter(t, tgArm()) // entry 120, SL 100, T 140/160
	s.FillEntry(SideCall, 12700)
	p := s.Position()
	if p.Entry != 12700 || p.SL != 10000 || p.Targets[0] != 14000 || p.Target != 14000 || p.Targets[1] != 16000 || !p.LateApplied {
		t.Fatalf("late fill %+v", p)
	}
	if len(*evs) != 1 || (*evs)[0] != "fill 12700 is 700 above entry 12000: stop 10000 unchanged, targets unchanged [14000 16000]" {
		t.Fatalf("events %q", *evs)
	}
	s.FillEntry(SideCall, 12700) // a second report changes nothing
	if p := s.Position(); p.SL != 10000 || p.Targets[0] != 14000 || len(*evs) != 1 {
		t.Fatalf("second report moved it %+v", p)
	}

	// Below the entry: no late fill (the stop moves down instead,
	// TestTGEarlyFillLowersStop), targets stay.
	s, evs = enter(t, tgArm())
	s.FillEntry(SideCall, 11950)
	if p := s.Position(); p.SL != 9950 || p.Targets[0] != 14000 || len(*evs) != 0 {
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
	s.OnTick(tgTick("45001", 12000, time.Second))
	sig, _, _ := s.FollowUp(tgFollow(9, model.TGActivate, 0))
	if p := s.Position(); p.Target != 13000 || len(p.Targets) != 2 || sig.TargetPaise != 16000 {
		t.Fatalf("bought %+v sig target %d", p, sig.TargetPaise)
	}

	// Bought late (fill 127): new targets are used exactly as sent.
	s = newS()
	s.Arm(def)
	s.OnTick(tgTick("45001", 12000, time.Second))
	s.FollowUp(tgFollow(9, model.TGActivate, 0))
	s.FillEntry(SideCall, 12700)
	if _, res, err := s.FollowUp(set(14000, 16000)); err != nil || res != TGTargetsSet {
		t.Fatalf("held: %s %v", res, err)
	}
	if p := s.Position(); p.Targets[0] != 14000 || p.Targets[1] != 16000 || p.Target != 14000 || p.SL != 10000 {
		t.Fatalf("held targets %+v", p)
	}

	// Targets at or below the entry are refused.
	if _, _, err := s.FollowUp(set(11000)); err == nil {
		t.Fatal("target below entry taken")
	}
}

// The cap is per option underlying: NIFTY 5 points, SENSEX and BANKNIFTY
// 10. On Active a premium above entry + cap drops the call (no order);
// within it, or below the entry, buys with a LIMIT at entry + cap.
func TestTGEntryCapPerIndex(t *testing.T) {
	caps := map[string]int64{"NIFTY": 500, "SENSEX": 1000, "BANKNIFTY": 1000}
	for _, tc := range []struct {
		und     string
		premium int64
		want    string
		limit   int64
	}{
		{"NIFTY", 12400, "ENTERED", 12500},
		{"NIFTY", 12500, "ENTERED", 12500},
		{"NIFTY", 12600, "DROPPED", 0},
		{"NIFTY", 11500, "ENTERED", 12500},
		{"SENSEX", 12900, "ENTERED", 13000},
		{"SENSEX", 13100, "DROPPED", 0},
		{"BANKNIFTY", 12900, "ENTERED", 13000},
		{"BANKNIFTY", 13100, "DROPPED", 0},
		{"FINNIFTY", 12250, "DROPPED", 0}, // not listed: EntryCapPaise 200
		{"FINNIFTY", 12150, "ENTERED", 12200},
	} {
		s := NewTelegramSignal("TG_X", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute,
			WaitActive: true, EntryCapPaise: 200, EntryCapByIndex: caps})
		a := tgArm() // entry 120, SL 100
		a.Call.Underlying = tc.und
		if _, err := s.Arm(a); err != nil {
			t.Fatal(err)
		}
		var dropped string
		s.SetOnEvent(func(_, ev, d string) {
			if ev == "DROPPED" {
				dropped = d
			}
		})
		s.OnTick(tgTick("45001", tc.premium, time.Minute))
		sig, res, err := s.FollowUp(tgFollow(9, model.TGActivate, 0))
		if err != nil || res != tc.want {
			t.Fatalf("%s %d: %s %v", tc.und, tc.premium, res, err)
		}
		if tc.want == "DROPPED" {
			if sig != nil || len(s.Arms()) != 0 || s.Position() != nil || !strings.Contains(dropped, "above cap") {
				t.Fatalf("%s %d: traded above cap %+v", tc.und, tc.premium, sig)
			}
			continue
		}
		if sig == nil || sig.EntryLimitPaise != tc.limit {
			t.Fatalf("%s %d: sig %+v", tc.und, tc.premium, sig)
		}
	}
}

// A fill below the call's entry moves the stop down by the difference
// (same risk from our price); the caller's targets stay, default targets
// move with the stop; once per trade.
func TestTGEarlyFillLowersStop(t *testing.T) {
	enter := func(t *testing.T, a TGArm) (*TelegramSignal, *[]string) {
		s := NewTelegramSignal("TG_TCI", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true,
			EntryCapPaise: 500, CallTargets: true, Lots: 3, T1ExitLots: 2})
		var evs []string
		s.SetOnEvent(func(_, ev, d string) {
			if ev == TGEarlyFill {
				evs = append(evs, d)
			}
		})
		if _, err := s.Arm(a); err != nil {
			t.Fatal(err)
		}
		s.OnTick(tgTick("45001", 11600, time.Minute))
		s.OnTick(tgTick("45001", 12000, time.Second))
		if sig, _, err := s.FollowUp(tgFollow(9, model.TGActivate, 0)); err != nil || sig == nil {
			t.Fatalf("active: %v", err)
		}
		return s, &evs
	}

	s, evs := enter(t, tgArm()) // entry 120, SL 100, T 140/160
	s.FillEntry(SideCall, 11600)
	p := s.Position()
	if p.SL != 9600 || p.Targets[0] != 14000 || p.Targets[1] != 16000 || p.Target != 14000 || !p.StopLowered {
		t.Fatalf("early fill %+v", p)
	}
	if len(*evs) != 1 || (*evs)[0] != "fill 11600 is 400 below entry 12000: stop 10000→9600, targets [14000 16000]→[14000 16000]" {
		t.Fatalf("events %q", *evs)
	}
	s.FillEntry(SideCall, 11500) // a second report does not shift again
	if p := s.Position(); p.SL != 9600 || len(*evs) != 1 {
		t.Fatalf("shifted twice %+v", p)
	}

	// Default targets move down with the stop.
	def := tgArm()
	def.Call.Targets, def.Call.TargetsDefault = []int64{13000}, true
	s, _ = enter(t, def)
	s.FillEntry(SideCall, 11600)
	if p := s.Position(); p.SL != 9600 || p.Targets[0] != 12600 || p.Target != 12600 {
		t.Fatalf("default targets %+v", p)
	}

	// Fill at the entry: nothing moves.
	s, evs = enter(t, tgArm())
	s.FillEntry(SideCall, 12000)
	if p := s.Position(); p.SL != 10000 || p.StopLowered || len(*evs) != 0 {
		t.Fatalf("fill at entry shifted %+v", p)
	}
}

// A fill above T1 (inside the cap) must not leave a target at or below
// our entry: that would exit at once, at a loss. T1 is dropped and the
// order target moves to the next target.
func TestTGFillAboveT1DropsT1(t *testing.T) {
	s := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute,
		WaitActive: true, EntryCapPaise: 1000, CallTargets: true})
	a := tgArm()
	a.Call.Targets = []int64{12300, 14000}
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 12050, time.Minute))
	if sig, _, err := s.FollowUp(tgFollow(9, model.TGActivate, 0)); err != nil || sig == nil {
		t.Fatalf("active: %+v %v", sig, err)
	}
	s.FillEntry(SideCall, 12400)
	p := s.Position()
	if p == nil || p.Target != 14000 || len(p.Targets) != 1 || p.Targets[0] != 14000 {
		t.Fatalf("position after fill above T1 %+v", p)
	}
	if sig := s.OnTick(tgTick("45001", 12400, 2*time.Minute)); sig != nil {
		t.Fatalf("exited at a target below entry: %+v", sig)
	}
}
