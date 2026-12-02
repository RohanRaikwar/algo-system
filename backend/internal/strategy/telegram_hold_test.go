package strategy

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// A regex call with default targets: 1 lot, its target held for the
// LLM's targets for TargetHold after publish.
func defaultTargetTG(t *testing.T, hold time.Duration) *TelegramSignal {
	t.Helper()
	s := NewTelegramSignal("", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, LadderTrailPct: 10,
		ArmFor: 30 * time.Minute, CallTargets: true, Lots: 3, T1ExitLots: 2,
		TargetHold: hold, DefaultTargetLots: 1})
	a := tgArm()
	a.Call.TriggerPaise, a.Call.SLPaise, a.Call.Targets = 17200, 16200, []int64{18200}
	a.Call.TargetsDefault, a.Call.Source, a.Call.PublishedAt = true, "REGEX_FIRST", tgT0.Add(time.Minute)
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	sig := s.OnTick(tgTick("45001", 17200, time.Minute))
	if sig == nil || sig.Action != ActionBuy {
		t.Fatalf("entry %+v", sig)
	}
	if sig.Lots != 1 {
		t.Fatalf("default-target trade lots %d, want 1", sig.Lots)
	}
	return s
}

func TestTGDefaultTargetHeldThenApplies(t *testing.T) {
	s := defaultTargetTG(t, 3*time.Second)
	if sig := s.OnTick(tgTick("45001", 17200, time.Minute)); sig != nil {
		t.Fatal("unexpected signal")
	}
	if _, target := s.ExitLevels(); target != 0 {
		t.Fatalf("exchange target %d during the hold, want 0", target)
	}
	var events []string
	s.SetOnEvent(func(_, e, _ string) { events = append(events, e) })
	// At the default target within the hold: no exit.
	if sig := s.OnTick(tgTick("45001", 18300, time.Minute+time.Second)); sig != nil {
		t.Fatalf("exit during the hold: %+v", sig)
	}
	// After the hold, the default target exits the whole lot.
	sig := s.OnTick(tgTick("45001", 18300, time.Minute+4*time.Second))
	if sig == nil || sig.ExitLots != 0 || !strings.HasPrefix(sig.Reason, "TG TARGET") {
		t.Fatalf("after the hold %+v", sig)
	}
	if !strings.Contains(strings.Join(events, ","), TGTargetHold+","+TGTargetHoldEnd) {
		t.Fatalf("events %v", events)
	}
}

func TestTGStopNotHeld(t *testing.T) {
	s := defaultTargetTG(t, 3*time.Second)
	sig := s.OnTick(tgTick("45001", 16100, time.Minute+time.Second))
	if sig == nil || sig.Action != ActionExit || !strings.HasPrefix(sig.Reason, "TG SL") {
		t.Fatalf("stop during the hold %+v", sig)
	}
}

func TestTGLLMTargetsEndHold(t *testing.T) {
	s := defaultTargetTG(t, 3*time.Second)
	f := model.TGFollowUp{ChatID: 1, MsgID: 9, ReplyToMsgID: 9, Action: model.TGSetTargets, Targets: []int64{19200, 20200}}
	if _, res, err := s.FollowUp(f); err != nil || res != TGTargetsSet {
		t.Fatalf("set_targets: %s %v", res, err)
	}
	if _, target := s.ExitLevels(); target != 20200 { // a real position rides to the last
		t.Fatalf("exchange target %d, want 20200", target)
	}
	// The old default level is passed: no exit. The new T1 exits the lot.
	if sig := s.OnTick(tgTick("45001", 18300, time.Minute+time.Second)); sig != nil {
		t.Fatalf("exit at the old default: %+v", sig)
	}
	sig := s.OnTick(tgTick("45001", 19200, time.Minute+2*time.Second))
	if sig == nil || sig.ExitLots != 0 || !strings.HasPrefix(sig.Reason, "TG TARGET") {
		t.Fatalf("new T1 %+v", sig)
	}
}

func TestTGCallerTargetsKeepLots(t *testing.T) {
	s := NewTelegramSignal("", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 30 * time.Minute,
		CallTargets: true, Lots: 3, T1ExitLots: 2, TargetHold: 3 * time.Second, DefaultTargetLots: 1})
	a := tgArm()
	a.Call.Source, a.Call.PublishedAt = "REGEX_FIRST", tgT0.Add(time.Minute)
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	sig := s.OnTick(tgTick("45001", 12000, time.Minute))
	if sig == nil || sig.Lots != 3 {
		t.Fatalf("caller-target entry %+v", sig)
	}
	if p := s.Position(); p.TargetHeld {
		t.Fatal("caller targets held")
	}
}

// set_targets before entry: the call is no longer on default targets,
// so it buys the full size.
func TestTGLLMTargetsBeforeEntryFullLots(t *testing.T) {
	s := NewTelegramSignal("", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 30 * time.Minute,
		CallTargets: true, Lots: 3, T1ExitLots: 2, TargetHold: 3 * time.Second, DefaultTargetLots: 1})
	a := tgArm()
	a.Call.Targets, a.Call.TargetsDefault = []int64{13000}, true
	a.Call.Source, a.Call.PublishedAt = "REGEX_FIRST", tgT0
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	f := model.TGFollowUp{ChatID: 1, MsgID: 9, ReplyToMsgID: 9, Action: model.TGSetTargets, Targets: []int64{14000, 16000}}
	if _, _, err := s.FollowUp(f); err != nil {
		t.Fatal(err)
	}
	sig := s.OnTick(tgTick("45001", 12000, time.Minute))
	if sig == nil || sig.Lots != 3 || sig.TargetPaise != 16000 {
		t.Fatalf("entry %+v", sig)
	}
}
