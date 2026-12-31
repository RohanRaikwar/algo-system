package strategy

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// A channel can require the caller's own stop loss and/or target
// (SetNeedLevels): a call on our default levels waits for them.

func levelsArm(slDefault, tgtDefault bool) TGArm {
	a := tgArm()
	a.Call.SLDefault, a.Call.TargetsDefault = slDefault, tgtDefault
	return a
}

func levelsTG(t *testing.T, waitActive, needSL, needTarget bool, a TGArm) (*TelegramSignal, *[]string) {
	t.Helper()
	s := NewTelegramSignal("", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 30 * time.Minute,
		EntryCapPaise: 1000, CallTargets: true, WaitActive: waitActive})
	s.SetNeedLevels(needSL, needTarget)
	var ev []string
	s.SetOnEvent(func(_, e, d string) { ev = append(ev, e+" "+d) })
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	return s, &ev
}

func slPost(sl int64) model.TGFollowUp {
	f := tgWaitFollow(20, model.TGMoveSL, 3*time.Minute)
	f.NewSLPaise = sl
	return f
}

func tgtPost(t ...int64) model.TGFollowUp {
	f := tgWaitFollow(21, model.TGSetTargets, 3*time.Minute)
	f.Targets = t
	return f
}

func follow(t *testing.T, s *TelegramSignal, f model.TGFollowUp) *Signal {
	t.Helper()
	sig, _, err := s.FollowUp(f)
	if err != nil {
		t.Fatalf("%s: %v", f.Action, err)
	}
	return sig
}

func isBuy(sig *Signal) bool { return sig != nil && sig.Action == ActionBuy }

// Neither the price nor the caller's Active buys a call that lacks a
// needed level; one that has them buys as before.
func TestTGNeedLevelsHoldsTheBuy(t *testing.T) {
	for _, c := range []struct {
		name                  string
		needSL, needTarget    bool
		slDefault, tgtDefault bool
		waits                 bool
		missing               string
	}{
		{"both off", false, false, true, true, false, ""},
		{"needs stop, hidden", true, false, true, false, true, "stop loss"},
		{"needs stop, only target hidden", true, false, false, true, false, ""},
		{"needs target, hidden", false, true, false, true, true, "target"},
		{"needs target, only stop hidden", false, true, true, false, false, ""},
		{"needs both, both hidden", true, true, true, true, true, "stop loss and target"},
		{"needs both, one hidden", true, true, true, false, true, "stop loss"},
		{"needs both, all given", true, true, false, false, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := levelsTG(t, false, c.needSL, c.needTarget, levelsArm(c.slDefault, c.tgtDefault))
			if got := s.MissingLevels("1:9"); got != c.missing {
				t.Fatalf("missing %q, want %q", got, c.missing)
			}
			if got := isBuy(s.OnTick(tgTick("45001", 12100, time.Minute))); got == c.waits {
				t.Fatalf("buy on price %v", got)
			}
			s, _ = levelsTG(t, true, c.needSL, c.needTarget, levelsArm(c.slDefault, c.tgtDefault))
			s.OnTick(tgTick("45001", 12100, time.Minute))
			if got := isBuy(follow(t, s, tgWaitFollow(10, model.TGActivate, 2*time.Minute))); got == c.waits {
				t.Fatalf("buy on Active %v", got)
			}
			if c.waits && isBuy(s.OnTick(tgTick("45001", 12150, 3*time.Minute))) {
				t.Fatal("bought on the tick after Active")
			}
		})
	}
}

func TestTGLevelsThenBuy(t *testing.T) {
	// Buy on price: the price buys once the levels are in.
	s, ev := levelsTG(t, false, true, true, levelsArm(true, true))
	s.OnTick(tgTick("45001", 12100, time.Minute))
	if sig := follow(t, s, tgtPost(15000)); sig != nil || s.MissingLevels("1:9") != "stop loss" {
		t.Fatalf("target only: %+v missing %q", sig, s.MissingLevels("1:9"))
	}
	if isBuy(s.OnTick(tgTick("45001", 12100, 2*time.Minute))) {
		t.Fatal("bought without the stop")
	}
	if sig := follow(t, s, slPost(9000)); sig != nil { // below our default 10000
		t.Fatalf("not confirmed, bought: %+v", sig)
	}
	if !slices.ContainsFunc(*ev, func(e string) bool { return strings.HasPrefix(e, TGLevelsReady) }) {
		t.Fatalf("no %s: %v", TGLevelsReady, *ev)
	}
	if sig := s.OnTick(tgTick("45001", 12100, 4*time.Minute)); !isBuy(sig) || sig.StopPaise != 9000 || sig.TargetPaise != 15000 {
		t.Fatalf("buy %+v", sig)
	}

	// Wait for Active: the levels alone do not buy, Active then does.
	s, _ = levelsTG(t, true, true, false, levelsArm(true, false))
	s.OnTick(tgTick("45001", 12100, time.Minute))
	if follow(t, s, slPost(10500)) != nil || s.OnTick(tgTick("45001", 12100, 4*time.Minute)) != nil {
		t.Fatal("bought without Active")
	}
	if sig := follow(t, s, tgWaitFollow(30, model.TGActivate, 5*time.Minute)); !isBuy(sig) || sig.StopPaise != 10500 {
		t.Fatalf("Active: %+v", sig)
	}
}

// Active before the levels is kept: the last missing level buys, once, at
// most at the cap.
func TestTGEarlyActiveBuysWhenLevelsArrive(t *testing.T) {
	for _, wait := range []bool{true, false} {
		s, ev := levelsTG(t, wait, true, true, levelsArm(true, true))
		s.OnTick(tgTick("45001", 11900, time.Minute))
		follow(t, s, tgWaitFollow(10, model.TGActivate, 2*time.Minute))
		if l := (*ev)[len(*ev)-1]; !strings.HasPrefix(l, TGLevelsMissing) {
			t.Fatalf("event %q", l)
		}
		if follow(t, s, slPost(10500)) != nil {
			t.Fatal("bought without target")
		}
		sig := follow(t, s, tgtPost(15000))
		if !isBuy(sig) || sig.EntryLimitPaise != 13000 || sig.EntryTriggerPaise != 0 || sig.StopPaise != 10500 {
			t.Fatalf("wait %v: %+v", wait, sig)
		}
		if isBuy(s.OnTick(tgTick("45001", 12100, 4*time.Minute))) || s.Position() == nil {
			t.Fatal("bought twice")
		}
	}
	// Above entry + cap: dropped, as a plain Active is.
	s, ev := levelsTG(t, true, true, false, levelsArm(true, false))
	s.OnTick(tgTick("45001", 13500, time.Minute))
	follow(t, s, tgWaitFollow(10, model.TGActivate, 2*time.Minute))
	if sig := follow(t, s, slPost(10500)); sig != nil || len(s.Arms()) != 0 {
		t.Fatalf("above cap: %+v", sig)
	}
	if l := (*ev)[len(*ev)-1]; !strings.HasPrefix(l, "DROPPED premium 13500 above cap") {
		t.Fatalf("event %q", l)
	}
}

// Before any price: the levels start the usual short wait for one.
func TestTGEarlyActiveNoPriceYet(t *testing.T) {
	s, _ := levelsTG(t, true, true, false, levelsArm(true, false))
	follow(t, s, tgWaitFollow(10, model.TGActivate, time.Minute))
	if s.AwaitsPrice("1:9") || s.BuyUnpriced("1:9", tgT0) != nil {
		t.Fatal("waits for a price without the stop")
	}
	if follow(t, s, slPost(10500)) != nil || !s.AwaitsPrice("1:9") {
		t.Fatal("does not wait for the first price")
	}
	if !isBuy(s.BuyUnpriced("1:9", tgT0.Add(4*time.Minute))) {
		t.Fatal("a dead feed blocks the caller")
	}
}

func TestTGLevelsFromEdit(t *testing.T) {
	s, _ := levelsTG(t, true, true, false, levelsArm(true, false))
	s.OnTick(tgTick("45001", 12100, time.Minute))
	follow(t, s, tgWaitFollow(10, model.TGActivate, 2*time.Minute))
	e := levelsArm(true, false) // still hidden: Active is not forgotten
	e.Call.Edited = true
	s.Arm(e)
	if isBuy(s.OnTick(tgTick("45001", 12100, 3*time.Minute))) {
		t.Fatal("bought without the stop")
	}
	e.Call.SLDefault, e.Call.SLPaise = false, 10400
	if _, err := s.Arm(e); err != nil {
		t.Fatal(err)
	}
	if sig := s.OnTick(tgTick("45001", 12100, 4*time.Minute)); !isBuy(sig) || sig.StopPaise != 10400 {
		t.Fatalf("edit with the stop: %+v", sig)
	}
}

// The early Active survives a restart.
func TestTGEarlyActiveRestart(t *testing.T) {
	s, _ := levelsTG(t, true, true, false, levelsArm(true, false))
	s.OnTick(tgTick("45001", 12100, time.Minute))
	follow(t, s, tgWaitFollow(10, model.TGActivate, 2*time.Minute))
	b, _ := json.Marshal(s.Arms())
	var arms []TGArm
	if err := json.Unmarshal(b, &arms); err != nil {
		t.Fatal(err)
	}
	r := NewTelegramSignal("", 65, TelegramSignalConfig{ArmFor: 30 * time.Minute, EntryCapPaise: 1000, WaitActive: true})
	r.SetNeedLevels(true, false)
	r.RestoreArms(arms, tgT0.Add(3*time.Minute))
	if isBuy(r.OnTick(tgTick("45001", 12100, 3*time.Minute))) {
		t.Fatal("bought without the stop")
	}
	if !isBuy(follow(t, r, slPost(10500))) {
		t.Fatal("Active forgotten")
	}
}

// The switch applies to a waiting call, never to a trade.
func TestTGNeedLevelsSwitched(t *testing.T) {
	s, _ := levelsTG(t, true, true, false, levelsArm(true, false))
	s.OnTick(tgTick("45001", 12100, time.Minute))
	follow(t, s, tgWaitFollow(10, model.TGActivate, 2*time.Minute))
	s.SetNeedLevels(false, false)
	if !isBuy(s.OnTick(tgTick("45001", 12100, 3*time.Minute))) {
		t.Fatal("switched off: the confirmed call does not buy")
	}
	s.SetNeedLevels(true, true)
	if sig := s.OnTick(tgTick("45001", 9900, 4*time.Minute)); sig == nil || sig.Action != ActionExit {
		t.Fatalf("open trade lost its stop: %+v", sig)
	}

	s, ev := levelsTG(t, false, false, false, levelsArm(true, false))
	s.SetNeedLevels(true, false)
	if len(*ev) != 1 || (*ev)[0] != TGLevelsMissing+" waiting for the caller's stop loss" {
		t.Fatalf("events %v", *ev)
	}
	if isBuy(s.OnTick(tgTick("45001", 12100, time.Minute))) {
		t.Fatal("switched on: still buys")
	}
}

func TestTGMissingLevelsEnds(t *testing.T) {
	s, ev := levelsTG(t, false, true, true, levelsArm(true, true))
	s.OnTick(tgTick("45001", 12100, 31*time.Minute))
	if l := (*ev)[len(*ev)-1]; l != "DROPPED expired: no stop loss and target from the caller within 30m0s (entry 12000)" {
		t.Fatalf("event %q", l)
	}
	s, _ = levelsTG(t, false, true, true, levelsArm(true, true))
	follow(t, s, tgWaitFollow(10, model.TGCancel, time.Minute))
	if len(s.Arms()) != 0 {
		t.Fatal("cancel did not drop the call")
	}
	// "Wait for price" takes the early Active back.
	s, _ = levelsTG(t, true, true, false, levelsArm(true, false))
	s.OnTick(tgTick("45001", 12100, time.Minute))
	follow(t, s, tgWaitFollow(10, model.TGActivate, 2*time.Minute))
	follow(t, s, tgWaitFollow(11, model.TGWaitPrice, 2*time.Minute))
	if isBuy(follow(t, s, slPost(10500))) {
		t.Fatal("bought after wait for price")
	}
	// A misread contract is still caught on its first price.
	s, _ = levelsTG(t, false, true, false, levelsArm(true, false))
	s.OnTick(tgTick("45001", 30000, time.Minute))
	if len(s.Arms()) != 0 {
		t.Fatal("wrong contract kept")
	}
}

// Without the switch a waiting call's stop only moves up, as before.
func TestTGWaitingStopOnlyUpWithoutSwitch(t *testing.T) {
	s, _ := levelsTG(t, true, false, false, levelsArm(true, false))
	if _, _, err := s.FollowUp(slPost(9000)); err == nil {
		t.Fatal("stop lowered")
	}
}
