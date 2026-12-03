package orderexec

import (
	"strings"
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

type alerts struct {
	mu  sync.Mutex
	got []string
}

func (a *alerts) add(m string) { a.mu.Lock(); a.got = append(a.got, m); a.mu.Unlock() }
func (a *alerts) list() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.got...)
}

// A BUY refused for an open opposite-side position tells the strategy, so
// it does not follow (and log) a trade that was never bought.
func TestRefusedEntry_OppositeSideTellsStrategy(t *testing.T) {
	oe := exitTestExecutor(10)
	var d drops
	oe.SetEntryDropListener(d.listen)
	oe.ExecuteSignal(sig(model.ActionBuy)) // CALL open
	put := sig(model.ActionBuy)
	put.Side = model.SidePut
	oe.ExecuteSignal(put)
	if d.n() != 1 || !strings.Contains(d.why[0], "opposite-side") {
		t.Fatalf("drops %v, want one opposite-side refusal", d.why)
	}
	if _, ok := oe.entry(oe.positionKey(put)); ok {
		t.Fatal("PUT entry stored")
	}
}

// A BUY for a key the executor already holds is not dropped (the
// strategy's exit closes that position) but alerts once per stuck entry.
func TestRefusedEntry_AlreadyOpenAlertsOnce(t *testing.T) {
	oe := exitTestExecutor(10)
	var d drops
	var a alerts
	oe.SetEntryDropListener(d.listen)
	oe.SetAlerter(a.add)
	oe.ExecuteSignal(sig(model.ActionBuy))
	oe.ExecuteSignal(sig(model.ActionBuy))
	oe.ExecuteSignal(sig(model.ActionBuy))
	if d.n() != 0 {
		t.Fatalf("drops %v, want none", d.why)
	}
	if got := a.list(); len(got) != 1 || !strings.Contains(got[0], "already holds") {
		t.Fatalf("alerts %v, want one", got)
	}
	// A new stuck entry alerts again.
	oe.ExecuteSignal(sig(model.ActionExit))
	oe.ExecuteSignal(sig(model.ActionBuy))
	oe.ExecuteSignal(sig(model.ActionBuy))
	if got := a.list(); len(got) != 2 {
		t.Fatalf("alerts %v, want two", got)
	}
}

// Real entry gates (rate limiter, open breaker) tell the strategy too.
func TestRefusedEntry_RealGatesTellStrategy(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := liveExecutor(t, f)
	var d drops
	oe.SetEntryDropListener(d.listen)
	oe.rl = NewRateLimiter(1, time.Minute)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	oe.ExecuteSignal(realSig(model.ActionExit))
	oe.ExecuteSignal(realSig(model.ActionBuy))
	if d.n() != 1 || !strings.Contains(d.why[0], "rate limited") {
		t.Fatalf("drops %v, want rate limited", d.why)
	}
	if n := f.placedCount(); n != 2 {
		t.Fatalf("placed %d, want 2", n)
	}
}

// An exit is never refused and never reported as a dropped entry.
func TestRefusedEntry_ExitWithoutEntryNotDropped(t *testing.T) {
	oe := exitTestExecutor(10)
	var d drops
	oe.SetEntryDropListener(d.listen)
	oe.ExecuteSignal(sig(model.ActionExit))
	if d.n() != 0 {
		t.Fatalf("drops %v", d.why)
	}
}

// liveFor makes names real strategies on a fake broker.
func liveFor(t *testing.T, f *fakeAPI, names ...string) *OrderExecutor {
	oe := liveExecutor(t, f)
	for _, n := range names {
		oe.liveStrategies[n] = true
	}
	return oe
}

func tgSig(name string, side model.PositionSide, action model.Action) model.Signal {
	s := realSig(action)
	s.StrategyName, s.Side = name, side
	return s
}

// Telegram channels never block each other: channel A's real NIFTY CALL
// does not stop channel B's real NIFTY PUT.
func TestTGChannelsDoNotBlockEachOther(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := liveFor(t, f, "TG_A", "TG_B")
	var d drops
	oe.SetEntryDropListener(d.listen)
	oe.ExecuteSignal(tgSig("TG_A", model.SideCall, model.ActionBuy))
	oe.ExecuteSignal(tgSig("TG_B", model.SidePut, model.ActionBuy))
	for _, s := range []model.Signal{tgSig("TG_A", model.SideCall, model.ActionBuy), tgSig("TG_B", model.SidePut, model.ActionBuy)} {
		if e, ok := entryFor(oe, s); !ok || !e.Real {
			t.Fatalf("%s %s not held: %+v", s.StrategyName, s.Side, e)
		}
	}
	if d.n() != 0 {
		t.Fatalf("drops %v", d.why)
	}
}

// One trade per channel: a channel's own opposite side is still refused,
// and the strategy is told.
func TestTGChannelOwnOppositeRefused(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := liveFor(t, f, "TG_A")
	var d drops
	oe.SetEntryDropListener(d.listen)
	oe.ExecuteSignal(tgSig("TG_A", model.SideCall, model.ActionBuy))
	put := tgSig("TG_A", model.SidePut, model.ActionBuy)
	oe.ExecuteSignal(put)
	if _, ok := entryFor(oe, put); ok || d.n() != 1 {
		t.Fatalf("own PUT not refused: drops %v", d.why)
	}
}

// SR strategies keep the cross-strategy real guard on one index.
func TestSRCrossGuardKept(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := liveFor(t, f, "NIFTY50_SR")
	oe.ExecuteSignal(realSig(model.ActionBuy)) // NIFTY50_FNO real CALL
	put := tgSig("NIFTY50_SR", model.SidePut, model.ActionBuy)
	oe.ExecuteSignal(put)
	if _, ok := entryFor(oe, put); ok {
		t.Fatal("SR PUT placed against a real CALL of another SR strategy")
	}
	// A Telegram channel is not blocked by that SR CALL.
	oe.liveStrategies["TG_A"] = true
	tg := tgSig("TG_A", model.SidePut, model.ActionBuy)
	oe.ExecuteSignal(tg)
	if _, ok := entryFor(oe, tg); !ok {
		t.Fatal("TG PUT blocked by an SR CALL")
	}
}

// Paper: two channels on the same index both fill.
func TestTGPaperChannelsSameIndex(t *testing.T) {
	oe := exitTestExecutor(10)
	a, b := sig(model.ActionBuy), sig(model.ActionBuy)
	a.StrategyName, b.StrategyName, b.Side = "TG_A", "TG_B", model.SidePut
	oe.ExecuteSignal(a)
	oe.ExecuteSignal(b)
	for _, s := range []model.Signal{a, b} {
		if _, ok := entryFor(oe, s); !ok {
			t.Fatalf("%s not held", s.StrategyName)
		}
	}
}
