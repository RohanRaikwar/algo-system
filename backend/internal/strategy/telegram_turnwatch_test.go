package strategy

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// armRange arms a range call ("Buy trigger-high") on s.
func armRange(t *testing.T, s *TelegramSignal, trigger, high, sl int64) {
	t.Helper()
	a := tgArm()
	a.Call.TriggerPaise, a.Call.EntryHighPaise, a.Call.SLPaise = trigger, high, sl
	a.Call.Targets = nil
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
}

// feedTurn feeds prices as one tick per successive second and returns the
// first BUY signal and the tick index it fired on (-1 if none).
func feedTurn(s *TelegramSignal, prices []int64) (*Signal, int) {
	for i, p := range prices {
		if sig := s.OnTick(tgTick("45001", p, time.Duration(i)*time.Second)); sig != nil {
			return sig, i
		}
	}
	return nil, -1
}

func turnCfg(waitActive bool) TelegramSignalConfig {
	return TelegramSignalConfig{
		MaxPriceGapPct: 40, ArmFor: 30 * time.Minute, EntryCapPaise: 500,
		EntryCapByIndex: map[string]int64{"NIFTY": 500},
		MaxChasePct:     5, WaitActive: waitActive,
		TurnWatch: true, TurnWindow: 10 * time.Minute,
	}
}

// 1. Above-range fall, no turn: the premium starts above the range and keeps
// falling. No buy; the call is dropped when the watch window ends.
func TestTurnWatch_FallNoTurn(t *testing.T) {
	s := NewTelegramSignal("TG_X", 65, turnCfg(false))
	armRange(t, s, 8400, 8600, 7000)

	// Falling, new lows each second: never a turn.
	if sig, i := feedTurn(s, []int64{8800, 8700, 8500, 8400, 8200, 8000}); sig != nil {
		t.Fatalf("bought into the fall at tick %d: %+v", i, sig)
	}
	// A tick past the 10m window drops the call.
	if sig := s.OnTick(tgTick("45001", 7900, 11*time.Minute)); sig != nil {
		t.Fatalf("bought at window end: %+v", sig)
	}
	if len(s.Arms()) != 0 {
		t.Fatalf("arm not dropped: %d", len(s.Arms()))
	}
}

// 2. Above-range then turn: falls to a base above the range, then 5 rising 1s
// closes back inside the range → buy once, at the range-top cap.
func TestTurnWatch_AboveRangeTurn(t *testing.T) {
	s := NewTelegramSignal("TG_X", 65, turnCfg(false))
	armRange(t, s, 8400, 8600, 7000)

	prices := []int64{8800, 8600, 8400, 8200, 8250, 8300, 8350, 8400, 8450, 8500}
	sig, i := feedTurn(s, prices)
	if sig == nil {
		t.Fatal("no buy on the turn")
	}
	if sig.EntryLimitPaise != 8600 { // range top (8400 + 200)
		t.Fatalf("limit %d, want range top 8600", sig.EntryLimitPaise)
	}
	// Must not have fired during the fall (first new-low leg).
	if i < 5 {
		t.Fatalf("bought before the turn, at tick %d", i)
	}
}

// 3. In-range base then turn: an 78-80 call whose premium dips below the range
// (to 75) before turning. No buy during the dip; buy on the turn back into the
// range.
func TestTurnWatch_InRangeBaseTurn(t *testing.T) {
	s := NewTelegramSignal("TG_X", 65, turnCfg(false))
	armRange(t, s, 7800, 8000, 6500)

	prices := []int64{7900, 7700, 7600, 7500, 7550, 7650, 7750, 7800, 7850, 7900}
	sig, i := feedTurn(s, prices)
	if sig == nil {
		t.Fatal("no buy on the turn")
	}
	if sig.EntryLimitPaise != 8000 { // range top (7800 + 200)
		t.Fatalf("limit %d, want 8000", sig.EntryLimitPaise)
	}
	if sig.Price < 7800 {
		t.Fatalf("bought below the range at %d (tick %d)", sig.Price, i)
	}
}

// 4. Two keys. On a wait-for-Active channel neither the chart turn nor the
// caller's Active buys alone; both are required.
func TestTurnWatch_TwoKeys(t *testing.T) {
	rise := []int64{8800, 8600, 8400, 8200, 8250, 8300, 8350, 8400, 8450, 8500}

	// Turn confirmed, but no Active → no buy.
	s := NewTelegramSignal("TG_X", 65, turnCfg(true))
	armRange(t, s, 8400, 8600, 7000)
	if sig, i := feedTurn(s, rise); sig != nil {
		t.Fatalf("bought without the caller's Active at tick %d: %+v", i, sig)
	}

	// Active first, turn later → buy only on the turn.
	s = NewTelegramSignal("TG_X", 65, turnCfg(true))
	armRange(t, s, 8400, 8600, 7000)
	_, res, err := s.FollowUp(tgFollow(9, model.TGActivate, 0))
	if err != nil || res != "WATCH_TURN" {
		t.Fatalf("Active: %s %v", res, err)
	}
	sig, i := feedTurn(s, rise)
	if sig == nil {
		t.Fatal("no buy after Active + turn")
	}
	if i < 5 {
		t.Fatalf("bought before the turn, at tick %d", i)
	}
}

// 5. Rising above the range (the "not filled" fix): a 190-193 call while the
// premium is 194.5 and rising. It buys with the per-index cap, so the LIMIT
// sits above the current price and fills — not the range-top cap that a riser
// can never fill against.
func TestTurnWatch_RisingAboveRange(t *testing.T) {
	s := NewTelegramSignal("TG_NIFTY_CALL", 65, turnCfg(false))
	armRange(t, s, 19000, 19300, 17000)

	prices := []int64{19400, 19410, 19420, 19430, 19440, 19450, 19460, 19470}
	sig, _ := feedTurn(s, prices)
	if sig == nil {
		t.Fatal("no buy on the riser")
	}
	if sig.EntryLimitPaise != 19500 { // 19000 + per-index cap 500, above the 194.x premium
		t.Fatalf("limit %d, want 19500 (index cap, not range top)", sig.EntryLimitPaise)
	}
}

// 6. STRAT_TG_TURN_WATCH=false restores the old range path: a buy-on-price
// range call enters on the first premium at or above the trigger.
func TestTurnWatch_Off(t *testing.T) {
	cfg := turnCfg(false)
	cfg.TurnWatch = false
	s := NewTelegramSignal("TG_X", 65, cfg)
	armRange(t, s, 8400, 8600, 7000)

	sig := s.OnTick(tgTick("45001", 8500, time.Second))
	if sig == nil {
		t.Fatal("old path did not enter on the first in-range tick")
	}
	if sig.EntryLimitPaise != 8600 {
		t.Fatalf("limit %d, want range top 8600", sig.EntryLimitPaise)
	}
}
