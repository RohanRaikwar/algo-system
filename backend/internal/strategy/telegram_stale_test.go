package strategy

import (
	"encoding/json"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

func confirmAt(price int64) model.TGFollowUp {
	f := tgFollow(9, model.TGActivate, 0)
	f.ConfirmPricePaise = price
	return f
}

// newPriceTG is a channel with the call at entry 120 armed, cap 1.00.
func newPriceTG(t *testing.T, waitActive bool) (*TelegramSignal, *[]string) {
	t.Helper()
	s := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 15 * time.Minute,
		WaitActive: waitActive, EntryCapPaise: 100, TargetPct: 40})
	ev := &[]string{}
	s.SetOnEvent(func(_, e, _ string) { *ev = append(*ev, e) })
	if _, err := s.Arm(tgArm()); err != nil {
		t.Fatal(err)
	}
	return s, ev
}

func wantWait(t *testing.T, s *TelegramSignal, f model.TGFollowUp, buyAt int64) {
	t.Helper()
	sig, res, err := s.FollowUp(f)
	if err != nil || sig != nil || res != TGActiveWaitsPrice {
		t.Fatalf("sig=%v res=%s err=%v", sig, res, err)
	}
	if a := s.Arms(); len(a) != 1 || a[0].BuyAt != buyAt || a[0].Active {
		t.Fatalf("arms %+v, want BuyAt %d", a, buyAt)
	}
}

// "Active on 121" with our premium far below (Dec 23 #5938: 99.75) buys
// when the premium reaches 121, not before.
func TestTGPricedActiveBuysAtPrice(t *testing.T) {
	s, ev := newPriceTG(t, true)
	s.OnTick(tgTick("45001", 9975, time.Minute))
	wantWait(t, s, confirmAt(12100), 12100)
	if sig := s.OnTick(tgTick("45001", 12050, 2*time.Minute)); sig != nil {
		t.Fatalf("bought below the caller's price: %+v", sig)
	}
	sig := s.OnTick(tgTick("45001", 12100, 3*time.Minute))
	if sig == nil || sig.EntryLimitPaise != 12100 || sig.EntryTriggerPaise != 0 {
		t.Fatalf("not bought at the price: %+v", sig)
	}
	if e := *ev; e[len(e)-2] != "ACTIVE" || e[len(e)-1] != "ENTERED" {
		t.Fatalf("events %v", e)
	}

	// Past the cap in one tick: the cap rule drops the call.
	s, _ = newPriceTG(t, true)
	s.OnTick(tgTick("45001", 9975, time.Minute))
	wantWait(t, s, confirmAt(12050), 12050)
	if sig := s.OnTick(tgTick("45001", 12500, 2*time.Minute)); sig != nil || len(s.Arms()) != 0 {
		t.Fatalf("above the cap: %+v %+v", sig, s.Arms())
	}
}

// Within the cap below the caller's price, or on a plain Active, it buys now.
func TestTGPricedActiveBuysNow(t *testing.T) {
	for name, c := range map[string]struct{ last, price int64 }{
		"at the price": {12100, 12100}, "within the cap": {12050, 12100}, "above it": {12100, 12000}, "plain": {9975, 0},
	} {
		s, _ := newPriceTG(t, true)
		s.OnTick(tgTick("45001", c.last, time.Minute))
		if sig, res, _ := s.FollowUp(confirmAt(c.price)); sig == nil || res != "ENTERED" {
			t.Fatalf("%s: %v %s", name, sig, res)
		}
	}
	// Waiting for a price, then a plain Active.
	s, _ := newPriceTG(t, true)
	s.OnTick(tgTick("45001", 9975, time.Minute))
	wantWait(t, s, confirmAt(12100), 12100)
	if sig, res, _ := s.FollowUp(confirmAt(0)); sig == nil || res != "ENTERED" {
		t.Fatalf("plain Active after a price: %v %s", sig, res)
	}
}

// Of several prices the lowest counts.
func TestTGPricedActiveLowestWins(t *testing.T) {
	s, _ := newPriceTG(t, true)
	s.OnTick(tgTick("45001", 9975, time.Minute))
	wantWait(t, s, confirmAt(12100), 12100)
	wantWait(t, s, confirmAt(12300), 12100)
	wantWait(t, s, confirmAt(12000), 12000)
}

// Before the contract's first price: that price decides; with none the
// call is bought at the cap.
func TestTGPricedActiveBeforeFirstPrice(t *testing.T) {
	s, _ := newPriceTG(t, true)
	f := confirmAt(12100)
	f.ReceivedAt = tgT0
	wantWait(t, s, f, 12100)
	if !s.AwaitsPrice("1:9") {
		t.Fatal("does not wait for a price")
	}
	if sig := s.OnTick(tgTick("45001", 12020, time.Second)); sig == nil || !sig.TriggerAt.Equal(tgT0) {
		t.Fatalf("first price within the cap: %+v", sig)
	}

	s, _ = newPriceTG(t, true)
	wantWait(t, s, f, 12100)
	if sig := s.OnTick(tgTick("45001", 9975, time.Second)); sig != nil || s.AwaitsPrice("1:9") {
		t.Fatalf("first price far below: %+v", sig)
	}
	if sig := s.BuyUnpriced("1:9", tgT0); sig != nil {
		t.Fatalf("bought unpriced after a price: %+v", sig)
	}
	if sig := s.OnTick(tgTick("45001", 12050, 2*time.Second)); sig != nil {
		t.Fatalf("bought below the price: %+v", sig)
	}
	if sig := s.OnTick(tgTick("45001", 12100, time.Minute)); sig == nil || !sig.TriggerAt.IsZero() {
		t.Fatalf("at the price: %+v", sig)
	}

	s, _ = newPriceTG(t, true)
	wantWait(t, s, f, 12100)
	if sig := s.BuyUnpriced("1:9", tgT0); sig == nil || sig.EntryLimitPaise != 12100 {
		t.Fatalf("dead feed: %+v", sig)
	}
}

// A cancel, "Wait for price", an entry change and the arm window end the wait.
func TestTGPricedActiveWaitEnds(t *testing.T) {
	modify := tgFollow(9, model.TGModifyEntry, 0)
	modify.NewEntryPaise = 12050
	for name, f := range map[string]*model.TGFollowUp{
		"cancel": ptrTo(tgFollow(9, model.TGCancel, 0)), "wait": ptrTo(tgFollow(9, model.TGWaitPrice, 0)), "modify": &modify, "window": nil,
	} {
		s, _ := newPriceTG(t, true)
		s.OnTick(tgTick("45001", 9975, time.Minute))
		wantWait(t, s, confirmAt(12100), 12100)
		at := 2 * time.Minute
		if f == nil {
			at = 16 * time.Minute
		} else if _, _, err := s.FollowUp(*f); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if sig := s.OnTick(tgTick("45001", 12100, at)); sig != nil {
			t.Fatalf("%s: bought %+v", name, sig)
		}
	}
}

func ptrTo[T any](v T) *T { return &v }

// The price to wait for survives a restart.
func TestTGPricedActiveRestored(t *testing.T) {
	s, _ := newPriceTG(t, true)
	s.OnTick(tgTick("45001", 9975, time.Minute))
	wantWait(t, s, confirmAt(12100), 12100)
	b, err := json.Marshal(s.Arms())
	if err != nil {
		t.Fatal(err)
	}
	var arms []TGArm
	if err := json.Unmarshal(b, &arms); err != nil {
		t.Fatal(err)
	}
	s2 := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true, EntryCapPaise: 100})
	s2.RestoreArms(arms, tgT0.Add(2*time.Minute))
	if sig := s2.OnTick(tgTick("45001", 12050, 3*time.Minute)); sig != nil {
		t.Fatalf("bought below: %+v", sig)
	}
	if sig := s2.OnTick(tgTick("45001", 12100, 4*time.Minute)); sig == nil {
		t.Fatal("not bought at the price")
	}
}

// Buy on price: the call's own entry still buys first, and the trade
// counts as confirmed.
func TestTGPricedActiveBuyOnPrice(t *testing.T) {
	s, _ := newPriceTG(t, false)
	s.OnTick(tgTick("45001", 11000, time.Minute))
	wantWait(t, s, confirmAt(12500), 12500)
	if sig := s.OnTick(tgTick("45001", 12000, 2*time.Minute)); sig == nil {
		t.Fatal("own entry did not buy")
	}
	if p := s.Position(); p == nil || !p.Arm.Active || p.Arm.BuyAt != 0 {
		t.Fatalf("position %+v", p)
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
