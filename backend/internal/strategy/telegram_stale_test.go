package strategy

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// A confirmation that names the caller's price is not bought while our own
// premium is far below it (Dec 23 #5938: "Buy at 121", our premium 99.75).
func TestTGActiveStaleConfirmPrice(t *testing.T) {
	newArm := func() *TelegramSignal {
		s := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 15 * time.Minute,
			WaitActive: true, EntryCapPaise: 100, TargetPct: 40})
		if _, err := s.Arm(tgArm()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	confirm := func(price int64) model.TGFollowUp {
		f := tgFollow(9, model.TGActivate, 0)
		f.ConfirmPricePaise = price
		return f
	}

	s := newArm()
	var ev string
	s.SetOnEvent(func(_, e, _ string) {
		if e == TGActiveStale {
			ev = e
		}
	})
	s.OnTick(tgTick("45001", 9975, time.Minute))
	sig, res, err := s.FollowUp(confirm(12100))
	if err != nil || sig != nil || res != TGActiveStale || ev != TGActiveStale {
		t.Fatalf("stale: sig=%v res=%s ev=%s err=%v", sig, res, ev, err)
	}
	// Still waiting: a later plain Active buys.
	if sig, res, _ := s.FollowUp(tgFollow(9, model.TGActivate, 0)); sig == nil || res != "ENTERED" {
		t.Fatalf("later Active: %v %s", sig, res)
	}

	s = newArm()
	s.OnTick(tgTick("45001", 12050, time.Minute)) // within the cap (1.00) of 121
	if sig, res, _ := s.FollowUp(confirm(12100)); sig == nil || res != "ENTERED" {
		t.Fatalf("near price: %v %s", sig, res)
	}

	s = newArm()
	s.OnTick(tgTick("45001", 9975, time.Minute))
	if sig, res, _ := s.FollowUp(confirm(0)); sig == nil || res != "ENTERED" {
		t.Fatalf("plain Active: %v %s", sig, res)
	}
}

// A buy made by the caller's Active carries that post's receive time and
// Telegram lag, so the dashboard can time Telegram → order.
func TestTGEntryCarriesTriggerTiming(t *testing.T) {
	s := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 15 * time.Minute,
		WaitActive: true, EntryCapPaise: 100, TargetPct: 40})
	if _, err := s.Arm(tgArm()); err != nil {
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 12050, time.Minute))
	f := tgFollow(9, model.TGActivate, 0)
	f.ReceivedAt, f.RecvLagMS = time.Now().Add(-80*time.Millisecond), 650
	sig, res, _ := s.FollowUp(f)
	if sig == nil || res != "ENTERED" {
		t.Fatalf("not entered: %v %s", sig, res)
	}
	if !sig.TriggerAt.Equal(f.ReceivedAt) || sig.TriggerLagMS != 650 {
		t.Fatalf("trigger %v lag %d", sig.TriggerAt, sig.TriggerLagMS)
	}
}
