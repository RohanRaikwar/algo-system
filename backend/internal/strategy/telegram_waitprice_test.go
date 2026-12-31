package strategy

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Dec 10 LIVELONG HARI #193213: bought on price, "Wait for price", stopped,
// then "Active 215" ran to the target. These tests use the buy-on-price
// newTG (entry 120, stop 100, targets 140/160, window 30 min).

func tgWaitFollow(msg int, action model.TGFollowUpAction, at time.Duration) model.TGFollowUp {
	return model.TGFollowUp{ChatID: 1, MsgID: msg, ReplyToMsgID: 9, Action: action, ReceivedAt: tgT0.Add(at)}
}

// A stop loss in a trade ends the call, confirmed by the caller or not: a
// later Active buys nothing.
func TestTGStopEndsCall(t *testing.T) {
	s := newTG(t)
	exits := 0
	s.SetOnEvent(func(_, e, _ string) {
		if e == "EXIT" {
			exits++
		}
	})
	if sig := s.OnTick(tgTick("45001", 12100, time.Minute)); sig == nil || sig.Action != ActionBuy {
		t.Fatalf("no entry on price: %+v", sig)
	}
	if sig := s.OnTick(tgTick("45001", 9900, 2*time.Minute)); sig == nil || sig.Action != ActionExit {
		t.Fatalf("no stop exit: %+v", sig)
	}
	if exits != 1 || len(s.Arms()) != 0 {
		t.Fatalf("%d exits, still waiting: %+v", exits, s.Arms())
	}
	if sig, _, err := s.FollowUp(tgWaitFollow(11, model.TGActivate, 3*time.Minute)); sig != nil || err == nil {
		t.Fatalf("Active after the stop loss: %+v %v", sig, err)
	}
	if sig := s.OnTick(tgTick("45001", 12100, 4*time.Minute)); sig != nil {
		t.Fatalf("bought again: %+v", sig)
	}
}

// With an exchange entry order: filled, a stop loss ends the call; not
// filled, there was no trade and the call waits for the caller's Active.
func TestTGStopBeforeFillWaitsForActive(t *testing.T) {
	for _, filled := range []bool{true, false} {
		s, _ := newPriceTG(t, false)
		if sig := s.OnTick(tgTick("45001", 12000, time.Minute)); sig == nil {
			t.Fatal("no entry on price")
		}
		if filled {
			s.FillEntry(SideCall, 12000)
		}
		if sig := s.OnTick(tgTick("45001", 9900, 2*time.Minute)); sig == nil || sig.Action != ActionExit {
			t.Fatalf("filled=%v: no exit %+v", filled, sig)
		}
		a := s.Arms()
		if filled && len(a) != 0 || !filled && (len(a) != 1 || !a[0].NeedActive) {
			t.Fatalf("filled=%v: arms %+v", filled, a)
		}
	}
}

// "Wait for price" on a trade bought on price sells it and waits for the
// caller's Active.
func TestTGWaitPriceHeldSellsAndWaits(t *testing.T) {
	s := newTG(t)
	s.OnTick(tgTick("45001", 12100, time.Minute))
	sig, res, err := s.FollowUp(tgWaitFollow(10, model.TGWaitPrice, 90*time.Second))
	if err != nil || res != "EXIT" || sig == nil || sig.Action != ActionExit {
		t.Fatalf("wait for price on held: %s %v %+v", res, err, sig)
	}
	if s.Position() != nil {
		t.Fatal("still held")
	}
	if a := s.Arms(); len(a) != 1 || !a[0].NeedActive {
		t.Fatalf("not waiting for Active: %+v", a)
	}
	if sig := s.OnTick(tgTick("45001", 12100, 2*time.Minute)); sig != nil {
		t.Fatalf("bought on price after wait for price: %+v", sig)
	}
	// A second "wait for price" changes nothing.
	if _, _, err := s.FollowUp(tgWaitFollow(12, model.TGWaitPrice, 3*time.Minute)); err == nil {
		t.Fatal("second wait for price accepted")
	}
}

// "Wait for price" before the buy: the call waits for the Active.
func TestTGWaitPriceWaiting(t *testing.T) {
	s := newTG(t)
	if _, res, err := s.FollowUp(tgWaitFollow(10, model.TGWaitPrice, 30*time.Second)); err != nil || res != TGWaitPriceEvent {
		t.Fatalf("wait for price: %s %v", res, err)
	}
	if sig := s.OnTick(tgTick("45001", 12100, time.Minute)); sig != nil {
		t.Fatalf("bought on price: %+v", sig)
	}
	sig, _, err := s.FollowUp(tgWaitFollow(11, model.TGActivate, 2*time.Minute))
	if err != nil {
		t.Fatalf("Active: %v", err)
	}
	if sig == nil {
		sig = s.OnTick(tgTick("45001", 12100, 3*time.Minute))
	}
	if sig == nil || sig.Action != ActionBuy {
		t.Fatalf("no entry after Active: %+v", sig)
	}
}

// A trade the caller confirmed stays on "wait for price" and is not
// re-armed by its stop.
func TestTGWaitPriceConfirmedKept(t *testing.T) {
	s := NewTelegramSignal("", 65, TelegramSignalConfig{TargetPct: 40, MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 30 * time.Minute, WaitActive: true})
	if _, err := s.Arm(tgArm()); err != nil {
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 12100, time.Minute))
	if _, _, err := s.FollowUp(tgWaitFollow(11, model.TGActivate, 2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if s.Position() == nil {
		s.OnTick(tgTick("45001", 12100, 3*time.Minute))
	}
	if s.Position() == nil {
		t.Fatal("not bought on Active")
	}
	if _, _, err := s.FollowUp(tgWaitFollow(12, model.TGWaitPrice, 4*time.Minute)); err == nil {
		t.Fatal("confirmed trade sold on wait for price")
	}
	if sig := s.OnTick(tgTick("45001", 9900, 5*time.Minute)); sig == nil || sig.Action != ActionExit {
		t.Fatalf("no stop: %+v", sig)
	}
	if len(s.Arms()) != 0 {
		t.Fatal("confirmed trade re-armed")
	}
}

// No re-arm on a late stop, nor on a target exit.
func TestTGNoRearmLateOrTarget(t *testing.T) {
	s := newTG(t)
	s.OnTick(tgTick("45001", 12100, time.Minute))
	if sig := s.OnTick(tgTick("45001", 9900, 31*time.Minute)); sig == nil || sig.Action != ActionExit {
		t.Fatalf("no stop: %+v", sig)
	}
	if len(s.Arms()) != 0 {
		t.Fatal("re-armed after the window")
	}
	g := newTG(t)
	g.OnTick(tgTick("45001", 12100, time.Minute))
	for p := int64(12500); p <= 17000 && g.Position() != nil; p += 500 {
		g.OnTick(tgTick("45001", p, 2*time.Minute))
	}
	if g.Position() != nil || len(g.Arms()) != 0 {
		t.Fatalf("target exit: pos %+v arms %+v", g.Position(), g.Arms())
	}
}
