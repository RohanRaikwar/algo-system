package orderexec

import (
	"errors"
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// One position is sold once, whatever the replies and retries do.

// sells counts SELL orders sent (stops not counted).
func sells(f *fakeAPI) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.placed {
		if p["transactiontype"] == "SELL" && p["variety"] != stopVariety {
			n++
		}
	}
	return n
}

func heldPosition(t *testing.T, f *fakeAPI) *OrderExecutor {
	t.Helper()
	fastPersist(t, 3)
	f.autoStatus, f.autoAvg = "complete", 100.0
	setBrokerQty(f, "111", "75")
	oe := liveExecutor(t, f)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	return oe
}

func retryNow(oe *OrderExecutor) {
	sig := realSig(model.ActionExit)
	kl := oe.keyLock(oe.positionKey(sig))
	kl.Lock()
	defer kl.Unlock()
	oe.retryExitLocked(sig, 1)
}

func TestDoubleSell_ManyExitsAtOnce(t *testing.T) {
	f := &fakeAPI{}
	oe := heldPosition(t, f)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); oe.ExecuteSignal(realSig(model.ActionExit)) }()
	}
	wg.Wait()
	if n := sells(f); n != 1 {
		t.Fatalf("%d SELL orders, want 1", n)
	}
}

func TestDoubleSell_ExitWhileSellOpen(t *testing.T) {
	f := &fakeAPI{}
	oe := heldPosition(t, f)
	setStatus(f, "open")
	for range 3 {
		oe.ExecuteSignal(realSig(model.ActionExit))
	}
	retryNow(oe)
	if n := sells(f); n != 1 {
		t.Fatalf("%d SELL orders, want 1", n)
	}
}

// A SELL we gave up on as never arrived shows up late. Angel's position
// list still says 75. It is followed or booked, never sent again.
func TestDoubleSell_LostSellShowsUpLate(t *testing.T) {
	for _, status := range []string{"complete", "open"} {
		f := &fakeAPI{}
		oe := heldPosition(t, f)
		exitRetryDelays, exitRetrySlow = []time.Duration{time.Hour}, time.Hour
		sig := realSig(model.ActionExit)
		posKey := oe.positionKey(sig)
		kl := oe.keyLock(posKey)
		kl.Lock()
		oe.settleUnknown(sig, posKey, "SELL", "111", "NIFTY_CE", 10000, 75, "lost1")
		kl.Unlock()
		waitFor(t, "the sell to count as lost", func() bool {
			e, ok := entryFor(oe, sig)
			return ok && e.ExitOrderID == ""
		})
		f.setRow(map[string]any{"orderid": "LATE", "ordertag": "lost1", "transactiontype": "SELL", "symboltoken": "111",
			"exchange": "NFO", "orderstatus": status, "averageprice": 99.0, "filledshares": "75"})
		retryNow(oe)
		if n := sells(f); n != 0 {
			t.Fatalf("%s: sold again (%d orders)", status, n)
		}
		f.setRow(map[string]any{"orderid": "LATE", "ordertag": "lost1", "orderstatus": "complete", "averageprice": 99.0, "filledshares": "75"})
		waitFor(t, status+": close", func() bool { return !isOpen(oe) })
	}
}

// Another channel holds the same contract and ours is gone: the retry must
// not sell the other channel's lot.
func TestDoubleSell_LeavesAnotherChannelsLot(t *testing.T) {
	f := &fakeAPI{}
	oe := heldPosition(t, f)
	other := realSig(model.ActionBuy)
	other.StrategyName = "TG_OTHER"
	oe.storeEntry(other, OrderRecord{OrderID: "X", Symbol: "NIFTY_CE", Token: "111", Quantity: 75, Real: true,
		StrategyName: "TG_OTHER", PositionSide: string(model.SideCall), Timestamp: time.Now()})
	retryNow(oe) // broker holds 75, all of it TG_OTHER's
	time.Sleep(15 * time.Millisecond)
	if n := sells(f); n != 0 {
		t.Fatalf("sold the other channel's lot (%d orders)", n)
	}
}

// Without the order book a retry cannot know whether a SELL is working.
func TestDoubleSell_RetryWaitsForTheOrderBook(t *testing.T) {
	f := &fakeAPI{}
	oe := heldPosition(t, f)
	f.mu.Lock()
	f.bookErr = errors.New("timeout")
	f.mu.Unlock()
	retryNow(oe)
	if n := sells(f); n != 0 {
		t.Fatalf("sold blind (%d orders)", n)
	}
	f.mu.Lock()
	f.bookErr = nil
	f.mu.Unlock()
	waitFor(t, "the sell", func() bool { return !isOpen(oe) && sells(f) == 1 })
}

// Sell now or the end-of-day close after a lost sell checks like a retry.
func TestDoubleSell_NewExitAfterALostSell(t *testing.T) {
	f := &fakeAPI{}
	oe := heldPosition(t, f)
	exitRetryDelays, exitRetrySlow = []time.Duration{time.Hour}, time.Hour
	sig := realSig(model.ActionExit)
	oe.noteLostSell(oe.positionKey(sig), "lost1")
	f.setRow(map[string]any{"orderid": "LATE", "ordertag": "lost1", "transactiontype": "SELL", "symboltoken": "111",
		"orderstatus": "complete", "averageprice": 99.0, "filledshares": "75"})
	oe.ExecuteSignal(sig)
	if n := sells(f); n != 0 || isOpen(oe) {
		t.Fatalf("%d SELL orders, open=%v; want none, closed", n, isOpen(oe))
	}
}

// The late sell is still open: our resting stop must go, or both can sell.
func TestDoubleSell_LateSellRemovesTheStop(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := stopExecutor(t, f)
	oe.cfg.ExitModifiesStop = true
	setBrokerQty(f, "111", "75")
	oe.ExecuteSignal(realSig(model.ActionBuy))
	oe.noteLostSell(oe.positionKey(realSig(model.ActionExit)), "lost1")
	f.setRow(map[string]any{"orderid": "LATE", "ordertag": "lost1", "transactiontype": "SELL", "symboltoken": "111", "orderstatus": "open"})
	retryNow(oe)
	e, ok := entryFor(oe, realSig(model.ActionBuy))
	stop := f.rowFor("OID-2")
	if stop["orderstatus"] != "cancelled" || !ok || e.ExitOrderID != "LATE" || e.SLOrderID != "" || len(f.modifies()) != 0 {
		t.Fatalf("stop %v, entry %+v, calls %v", stop, e, f.calls())
	}
}

// The late sell filled only a part: that part is booked once, the rest sold.
func TestDoubleSell_LateSellFilledAPart(t *testing.T) {
	f := &fakeAPI{}
	oe := heldPosition(t, f)
	exitRetryDelays, exitRetrySlow = []time.Duration{time.Hour}, time.Hour
	oe.noteLostSell(oe.positionKey(realSig(model.ActionExit)), "lost1")
	f.setRow(map[string]any{"orderid": "LATE", "ordertag": "lost1", "transactiontype": "SELL", "symboltoken": "111",
		"orderstatus": "cancelled", "averageprice": 99.0, "filledshares": "25"})
	retryNow(oe) // books the 25
	setBrokerQty(f, "111", "50")
	retryNow(oe) // sells the rest
	if n := sells(f); n != 1 || isOpen(oe) || f.placedAt(f.placedCount() - 1)["quantity"] != "50" {
		t.Fatalf("%d SELL orders, open=%v, last %v; want one for 50", n, isOpen(oe), f.placedAt(f.placedCount()-1))
	}
}
