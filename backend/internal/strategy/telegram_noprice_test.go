package strategy

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

func newCapTG(t *testing.T) *TelegramSignal {
	t.Helper()
	s := NewTelegramSignal("TG_X", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true, EntryCapPaise: 500})
	if _, err := s.Arm(tgArm()); err != nil {
		t.Fatal(err)
	}
	return s
}

func activeAt(c model.TGSignal, at time.Time) model.TGFollowUp {
	return model.TGFollowUp{ChatID: c.ChatID, MsgID: 30, ReplyToMsgID: c.MsgID, Action: model.TGActivate, ReceivedAt: at}
}

// Active before the contract's first price: the first price decides. Far
// from the call's entry it is another contract, and nothing is bought.
func TestTGActiveWaitsForFirstPrice(t *testing.T) {
	for _, c := range []struct {
		name  string
		price int64
		buys  bool
	}{{"wrong contract", 3000, false}, {"fits", 12100, true}} {
		s := newCapTG(t)
		call := tgArm().Call
		sig, _, err := s.FollowUp(activeAt(call, tgT0))
		if err != nil || sig != nil {
			t.Fatalf("%s: bought without a price: %+v %v", c.name, sig, err)
		}
		sig = s.OnTick(tgTick("45001", c.price, time.Second))
		if (sig != nil) != c.buys {
			t.Fatalf("%s: signal %+v", c.name, sig)
		}
		if !c.buys && len(s.Arms()) != 0 {
			t.Fatalf("%s: still waiting", c.name)
		}
	}
}

// A wait a restart interrupted for minutes does not buy on the first price.
func TestTGActiveWaitTooOldAfterRestart(t *testing.T) {
	s := newCapTG(t)
	if _, _, err := s.FollowUp(activeAt(tgArm().Call, tgT0)); err != nil {
		t.Fatal(err)
	}
	a := s.Arms()[0]
	a.PriceBy = a.PriceBy.Add(-5 * time.Minute)
	s2 := NewTelegramSignal("TG_X", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true, EntryCapPaise: 500})
	if n := len(s2.RestoreArms([]TGArm{a}, tgT0)); n != 1 {
		t.Fatalf("restored %d", n)
	}
	if sig := s2.OnTick(tgTick("45001", 12100, time.Second)); sig != nil || len(s2.Arms()) != 0 {
		t.Fatalf("bought %+v", sig)
	}
}
