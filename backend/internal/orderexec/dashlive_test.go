package orderexec

import (
	"testing"

	"trading-systemv1/internal/model"
)

// The dashboard's Live switch puts a channel strategy in the real-order
// set without touching the env allowlist, and a switch-off never strands a
// trade that is still open at the broker.
func TestDashLive_SwitchAndDrain(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := liveExecutor(t, f)
	const ch = "TG_TEST"
	if oe.IsRealStrategy(ch) {
		t.Fatal("channel live before the switch")
	}
	if added, _ := oe.SetLiveChannels([]string{ch}); len(added) != 1 || added[0] != ch {
		t.Fatalf("added %v", added)
	}
	if !oe.IsRealStrategy(ch) || !oe.IsRealStrategy("NIFTY50_FNO") {
		t.Fatal("switch did not take, or the env allowlist was lost")
	}

	// Open a real entry for the channel, then switch it off.
	oe.mu.Lock()
	oe.entryOrders[ch+"|"+string(model.SideCall)] = OrderRecord{Real: true, Quantity: 75}
	oe.mu.Unlock()
	if _, removed := oe.SetLiveChannels(nil); len(removed) != 1 {
		t.Fatalf("removed %v", removed)
	}
	if !oe.IsRealStrategy(ch) {
		t.Fatal("exit of an open real trade would go to paper after the switch-off")
	}

	// Closed: now it is paper again.
	oe.mu.Lock()
	delete(oe.entryOrders, ch+"|"+string(model.SideCall))
	oe.mu.Unlock()
	if oe.IsRealStrategy(ch) {
		t.Fatal("channel still real with no open real trade")
	}
}

// A new BUY of a channel that is not live stays paper even with a live session.
func TestDashLive_OffChannelBuysPaper(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := liveExecutor(t, f)
	sig := realSig(model.ActionBuy)
	sig.StrategyName = "TG_OFF"
	oe.ExecuteSignal(sig)
	if f.placedCount() != 0 {
		t.Fatal("a channel with the Live switch off sent a real order")
	}
}

// The dashboard's master Real orders switch off: a new BUY goes paper, and
// the position it opens is not a real one. Switching it back on restores
// real BUYs. Exits are never blocked by it.
func TestRealEntriesOff_BuyPaperExitUntouched(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := liveExecutor(t, f)
	oe.UpdateLTP(model.Tick{Token: "111", Price: 10000})

	if !oe.SetRealEntriesOff(true) || oe.SetRealEntriesOff(true) {
		t.Fatal("SetRealEntriesOff must report only a change")
	}
	oe.ExecuteSignal(realSig(model.ActionBuy))
	if f.placedCount() != 0 {
		t.Fatal("real order sent with the Real orders switch off")
	}
	oe.ExecuteSignal(realSig(model.ActionExit)) // closes the paper entry

	oe.SetRealEntriesOff(false)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	if f.placedCount() != 1 {
		t.Fatalf("real BUY not sent after the switch went back on (placed %d)", f.placedCount())
	}
	// Switch off while that real trade is open: its exit still reaches Angel.
	oe.SetRealEntriesOff(true)
	oe.ExecuteSignal(realSig(model.ActionExit))
	if f.placedCount() < 2 {
		t.Fatal("exit of an open real trade was blocked by the switch")
	}
}

// ArmLive needs a logged-in session; a manager that never logged in is
// refused and the executor stays paper.
func TestArmLive_NeedsASession(t *testing.T) {
	oe := NewOrderExecutor(Config{LotSizeOf: lotOf(1), LogPrefix: "[test]"})
	if err := oe.ArmLive(nil); err == nil {
		t.Fatal("armed without a session manager")
	}
	if oe.liveSession() {
		t.Fatal("executor live without a session")
	}
}

func TestHasRealEntries(t *testing.T) {
	oe := NewOrderExecutor(Config{LotSizeOf: lotOf(1), LogPrefix: "[test]"})
	if oe.HasRealEntries() {
		t.Fatal("real entry in a fresh executor")
	}
	oe.mu.Lock()
	oe.entryOrders["TG_X|CALL"] = OrderRecord{Real: true}
	oe.mu.Unlock()
	if !oe.HasRealEntries() {
		t.Fatal("real entry not seen")
	}
}
