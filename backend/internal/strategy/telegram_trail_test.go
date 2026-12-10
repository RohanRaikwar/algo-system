package strategy

import (
	"strings"
	"testing"
	"time"
)

// trailTG holds a NIFTY CALL bought at 120 (stop 100, targets 140/160),
// price mode without a cap, with the stop trailing the best premium at the
// trade's own distance (20 points) in 1-point steps.
func trailTG(t *testing.T, mod func(*TelegramSignalConfig, *TGArm)) (*TelegramSignal, *[]string) {
	t.Helper()
	cfg := TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 30 * time.Minute,
		Trail: true, TrailStepPaise: 100}
	a := tgArm()
	if mod != nil {
		mod(&cfg, &a)
	}
	s := NewTelegramSignal("TG_X", 65, cfg)
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	var raised []string
	s.SetOnEvent(func(_, ev, d string) {
		if ev == TGSLRaised {
			raised = append(raised, d)
		}
	})
	if sig := s.OnTick(tgTick("45001", 12000, time.Minute)); sig == nil || sig.Action != ActionBuy {
		t.Fatalf("no entry: %+v", sig)
	}
	return s, &raised
}

func stopAfter(t *testing.T, s *TelegramSignal, price int64) int64 {
	t.Helper()
	if sig := s.OnTick(tgTick("45001", price, 2*time.Minute)); sig != nil {
		t.Fatalf("exit at %d: %+v", price, sig)
	}
	return s.Position().SL
}

func TestTGTrailPointForPoint(t *testing.T) {
	s, raised := trailTG(t, nil)
	for _, st := range []struct{ price, stop int64 }{
		{12050, 10000}, // +0.50: under the 1-point step
		{12100, 10100},
		{12500, 10500},
		{13000, 11000},
		{12400, 11000}, // never down
	} {
		if got := stopAfter(t, s, st.price); got != st.stop {
			t.Fatalf("premium %d: stop %d, want %d", st.price, got, st.stop)
		}
	}
	if n := len(*raised); n != 3 || !strings.Contains((*raised)[n-1], "trail 20 pts below best 13000 → stop 11000 (was 10500)") {
		t.Fatalf("events %q", *raised)
	}
	sig := s.OnTick(tgTick("45001", 11000, 3*time.Minute))
	if sig == nil || sig.Action != ActionExit || !strings.HasPrefix(sig.Reason, "TG RAISED STOP") ||
		sig.ExitAtPaise != 11000 || sig.ExitKind != ExitAtStop {
		t.Fatalf("exit %+v", sig)
	}
}

// A late fill moves entry and stop by the same amount: the distance stays
// the call's 20 points, measured from the fill.
func TestTGTrailAfterLateFill(t *testing.T) {
	s, _ := trailTG(t, nil)
	s.FillEntry(SideCall, 12400)
	if p := s.Position(); p.SL != 10400 || p.TrailRisk != 2000 {
		t.Fatalf("after fill: stop %d risk %d", p.SL, p.TrailRisk)
	}
	if got := stopAfter(t, s, 13000); got != 11000 {
		t.Fatalf("stop %d, want 11000", got)
	}
}

// A hand-set stop above the trail stays until the trail passes it.
func TestTGTrailKeepsHigherHandStop(t *testing.T) {
	s, _ := trailTG(t, nil)
	stopAfter(t, s, 12500)
	if err := s.SetLevels(SideCall, "", LevelEdit{FNOSL: 11500}); err != nil {
		t.Fatal(err)
	}
	if got := stopAfter(t, s, 13500); got != 11500 {
		t.Fatalf("hand stop moved: %d", got)
	}
	if got := stopAfter(t, s, 13600); got != 11600 {
		t.Fatalf("trail did not pass the hand stop: %d", got)
	}
	if s.Position().ManualSL {
		t.Fatal("trail stop still marked hand-set")
	}
}

func TestTGTrailOff(t *testing.T) {
	s, _ := trailTG(t, func(c *TelegramSignalConfig, _ *TGArm) { c.Trail = false })
	if got := stopAfter(t, s, 13500); got != 10000 {
		t.Fatalf("trailed with trail off: %d", got)
	}
}

// The ladder still wins when it gives the higher stop.
func TestTGTrailLadderWins(t *testing.T) {
	s, _ := trailTG(t, func(c *TelegramSignalConfig, a *TGArm) {
		c.LadderTrailPct = 10
		a.Call.SLPaise = 9000 // 30 points
	})
	// Best 140 = T1: ladder says cost 120, trail says 110.
	if got := stopAfter(t, s, 14000); got != 12000 {
		t.Fatalf("stop %d, want ladder 12000", got)
	}
}

// A position restored from a snapshot without TrailRisk uses entry − the
// call's stop.
func TestTGTrailRestoredPosition(t *testing.T) {
	s, _ := trailTG(t, nil)
	s.mu.Lock()
	s.pos.TrailRisk = 0
	s.mu.Unlock()
	if got := stopAfter(t, s, 12500); got != 10500 {
		t.Fatalf("stop %d, want 10500", got)
	}
}

// The dashboard switches the trail per channel: off keeps the raised stop
// and stops trailing; on trails again from the best.
func TestTGSetTrail(t *testing.T) {
	s, _ := trailTG(t, nil)
	if got := stopAfter(t, s, 12500); got != 10500 {
		t.Fatalf("trail on: stop %d", got)
	}
	s.SetTrail(false)
	if s.Trails() {
		t.Fatal("Trails() still on")
	}
	if got := stopAfter(t, s, 13500); got != 10500 {
		t.Fatalf("trail off: stop %d, want 10500 kept", got)
	}
	s.SetTrail(true)
	if got := stopAfter(t, s, 13600); got != 11600 {
		t.Fatalf("trail back on: stop %d, want 11600", got)
	}
}

// Breakeven: at +5 points the stop goes to entry + ₹0.50, then trails at
// half the trade's distance (10 points). Dec 10 TRADING PATHSALA #140820
// rose 10.7 points and fell back through a full-distance trail to −21.
func TestTGTrailBreakevenLock(t *testing.T) {
	s, raised := trailTG(t, func(c *TelegramSignalConfig, _ *TGArm) {
		c.BreakevenByIndex = map[string]int64{"NIFTY": 500}
		c.TrailLockPct = 50
	})
	for _, st := range []struct{ price, stop int64 }{
		{12450, 10450}, // under breakeven: full 20-point trail
		{12500, 12050}, // +5: breakeven floor
		{12900, 12050}, // half trail 11900 is below the floor
		{13100, 12050}, // 12100: under the 1-point step
		{13200, 12200}, // half trail passes the floor
		{13500, 12500},
	} {
		if got := stopAfter(t, s, st.price); got != st.stop {
			t.Fatalf("premium %d: stop %d, want %d", st.price, got, st.stop)
		}
	}
	if !strings.Contains(strings.Join(*raised, "|"), "breakeven: best 12500") {
		t.Fatalf("events %q", *raised)
	}
	sig := s.OnTick(tgTick("45001", 12400, 3*time.Minute))
	if sig == nil || sig.Action != ActionExit || !strings.Contains(sig.Reason, "TG RAISED STOP") {
		t.Fatalf("no exit at the locked stop: %+v", sig)
	}
}

// An underlying without breakeven points keeps the full-distance trail.
func TestTGTrailBreakevenOtherIndex(t *testing.T) {
	s, _ := trailTG(t, func(c *TelegramSignalConfig, _ *TGArm) {
		c.BreakevenByIndex = map[string]int64{"SENSEX": 1000}
		c.TrailLockPct = 50
	})
	if got := stopAfter(t, s, 13000); got != 11000 {
		t.Fatalf("NIFTY without breakeven: stop %d, want 11000", got)
	}
}
