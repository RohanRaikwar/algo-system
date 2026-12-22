package strategy

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// confirmTG is a buy-on-price channel holding the shape of 22 Dec LIVELONG
// HARI #194690: range 60-63, stop 45, target 75. Its events are in the
// returned slice.
func confirmTG(t *testing.T) (*TelegramSignal, *[]string) {
	t.Helper()
	s := NewTelegramSignal("", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 90 * time.Minute, EntryCapPaise: 500, CallTargets: true})
	ev := &[]string{}
	s.SetOnEvent(func(_, e, d string) { *ev = append(*ev, e+" "+d) })
	a := tgArm()
	a.Call.TriggerPaise, a.Call.EntryHighPaise, a.Call.SLPaise, a.Call.Targets = 6000, 6300, 4500, []int64{7500}
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	return s, ev
}

func countEvents(ev []string, name string) int {
	n := 0
	for _, e := range ev {
		if strings.HasPrefix(e, name+" ") {
			n++
		}
	}
	return n
}

// Not bought yet, price below the entry: the caller's Active buys at once
// with the caller's limit, and no exchange trigger that waits for 60.
func TestTGBuyOnPriceActiveBuysBelowEntry(t *testing.T) {
	for _, last := range []int64{5865, 0} { // 0 = no live price yet
		s, _ := confirmTG(t)
		if last > 0 {
			if sig := s.OnTick(tgTick("45001", last, time.Minute)); sig != nil {
				t.Fatalf("bought below the entry without the caller: %+v", sig)
			}
		}
		sig, res, err := s.FollowUp(tgWaitFollow(11, model.TGActivate, 2*time.Minute))
		if last == 0 && sig == nil && res == "ACTIVE" { // no price: bought after the wait
			sig, res = s.BuyUnpriced(s.Arms()[0].Call.Key(), tgT0.Add(2*time.Minute)), "ENTERED"
		}
		if err != nil || res != "ENTERED" || sig == nil || sig.Action != ActionBuy {
			t.Fatalf("last %d: Active did not buy: %+v %s %v", last, sig, res, err)
		}
		if sig.EntryLimitPaise != 6700 || sig.EntryTriggerPaise != 0 || sig.StopPaise != 4500 || sig.TargetPaise != 7500 {
			t.Fatalf("last %d: order %+v", last, sig)
		}
		if again := s.OnTick(tgTick("45001", 6155, 3*time.Minute)); again != nil {
			t.Fatalf("bought twice: %+v", again)
		}
	}
}

// The price alone still buys, with the exchange trigger.
func TestTGBuyOnPriceStillBuysOnPrice(t *testing.T) {
	s, _ := confirmTG(t)
	sig := s.OnTick(tgTick("45001", 6155, time.Minute))
	if sig == nil || sig.EntryTriggerPaise != 6000 || sig.EntryLimitPaise != 6700 {
		t.Fatalf("signal %+v", sig)
	}
}

// Active while the trade is held is remembered: no second buy now, and
// none after the stop loss.
func TestTGActiveWhileHeldRemembered(t *testing.T) {
	s, ev := confirmTG(t)
	s.OnTick(tgTick("45001", 6155, time.Minute))
	sig, res, err := s.FollowUp(tgWaitFollow(11, model.TGActivate, 2*time.Minute))
	if sig != nil || err != nil || res != TGConfirmedHeld {
		t.Fatalf("held Active: %+v %s %v", sig, res, err)
	}
	if p := s.Position(); p == nil || !p.Arm.Active {
		t.Fatalf("confirmation not kept: %+v", p)
	}
	if _, _, err := s.FollowUp(tgWaitFollow(12, model.TGActivate, 3*time.Minute)); err == nil || countEvents(*ev, TGConfirmedHeld) != 1 {
		t.Fatalf("second confirmation reported again: %v %q", err, *ev)
	}
	if sig := s.OnTick(tgTick("45001", 4400, 4*time.Minute)); sig == nil || sig.Action != ActionExit {
		t.Fatalf("no stop exit: %+v", sig)
	}
	if n := len(s.Arms()); n != 0 {
		t.Fatalf("confirmed call armed again: %d waiting", n)
	}
	if sig, _, err := s.FollowUp(tgWaitFollow(13, model.TGActivate, 5*time.Minute)); sig != nil || err == nil {
		t.Fatalf("finished call bought again: %+v", sig)
	}
}

// Bought on the caller's Active: its stop loss ends the call too.
func TestTGBoughtOnActiveNotRearmed(t *testing.T) {
	s, _ := confirmTG(t)
	s.OnTick(tgTick("45001", 5865, time.Minute))
	s.FollowUp(tgWaitFollow(11, model.TGActivate, 2*time.Minute))
	s.FillEntry(SideCall, 5865)
	if sig := s.OnTick(tgTick("45001", 4000, 3*time.Minute)); sig == nil || sig.Action != ActionExit {
		t.Fatalf("no stop exit: %+v", sig)
	}
	if len(s.Arms()) != 0 {
		t.Fatal("confirmed call armed again")
	}
}
