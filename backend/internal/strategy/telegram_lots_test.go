package strategy

import (
	"testing"
	"time"
)

// NIFTY trades buy one lot (LotsByIndex) and a one-lot trade sells whole
// at T1 even with ExitAllAtT1 off; other underlyings keep Lots and the
// partial at T1.
func TestTGLotsByIndexAndOneLotAtT1(t *testing.T) {
	cfg := TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 30 * time.Minute,
		CallTargets: true, Lots: 3, T1ExitLots: 2, LotsByIndex: map[string]int64{"NIFTY": 1}}

	s := NewTelegramSignal("", 65, cfg)
	if _, err := s.Arm(tgArm()); err != nil { // NIFTY 120 / 100, targets 140/160
		t.Fatal(err)
	}
	sig := s.OnTick(tgTick("45001", 12100, time.Minute))
	if sig == nil || sig.Lots != 1 || sig.TargetPaise != 14000 {
		t.Fatalf("NIFTY entry %+v", sig)
	}
	sig = s.OnTick(tgTick("45001", 14000, 2*time.Minute))
	if sig == nil || sig.Action != ActionExit || sig.ExitLots != 0 || s.Position() != nil {
		t.Fatalf("NIFTY T1 exit %+v pos %+v", sig, s.Position())
	}

	s = NewTelegramSignal("", 65, cfg)
	a := tgArm()
	a.Call.Underlying = "SENSEX"
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	if sig := s.OnTick(tgTick("45001", 12100, time.Minute)); sig == nil || sig.Lots != 3 || sig.TargetPaise != 16000 {
		t.Fatalf("SENSEX entry %+v", sig)
	}
	sig = s.OnTick(tgTick("45001", 14000, 2*time.Minute))
	if sig == nil || sig.ExitLots != 2 || s.Position() == nil {
		t.Fatalf("SENSEX partial %+v", sig)
	}
}
