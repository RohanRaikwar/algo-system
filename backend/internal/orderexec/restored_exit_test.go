package orderexec

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// restartedAfterLostExit buys, sends the exit, and returns an executor
// restored from the state saved before that exit: the crash came before the
// exit could be saved. exitRow is the SELL's order-book row.
func restartedAfterLostExit(t *testing.T, f *fakeAPI, exitStatus string) *OrderExecutor {
	t.Helper()
	old := exitRetryDelays
	exitRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { exitRetryDelays = old })
	oe := liveExecutor(t, f)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	data, err := oe.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if exitStatus != "" {
		f.mu.Lock()
		f.autoStatus = exitStatus
		f.mu.Unlock()
		oe.ExecuteSignal(realSig(model.ActionExit))
		f.setRow(map[string]any{"orderid": "OID-2", "ordertag": "lost", "orderstatus": exitStatus,
			"transactiontype": "SELL", "symboltoken": "111", "tradingsymbol": "NIFTY_CE", "averageprice": 105.0})
	}
	oe.Shutdown()
	next := liveExecutor(t, f)
	if err := next.Restore(data); err != nil {
		t.Fatal(err)
	}
	return next
}

func held(f *fakeAPI, qty string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.positions = []map[string]any{{"symboltoken": "111", "tradingsymbol": "NIFTY_CE", "exchange": "NFO", "netqty": qty}}
}

// The SELL sent before the crash still works at the broker: it is followed,
// not sent again.
func TestRestoredExit_FollowsWorkingSell(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := restartedAfterLostExit(t, f, "open")
	held(f, "75")
	oe.ExecuteSignal(realSig(model.ActionExit))
	if n := f.placedCount(); n != 2 {
		t.Fatalf("%d orders placed, want 2 (one BUY, one SELL)", n)
	}
	f.setRow(map[string]any{"orderid": "OID-2", "orderstatus": "complete", "transactiontype": "SELL", "symboltoken": "111", "averageprice": 105.0})
	waitFor(t, "the earlier SELL closes the position", func() bool {
		_, ok := entryFor(oe, realSig(model.ActionExit))
		return !ok
	})
}

// The SELL sent before the crash filled: the position is closed, not sold
// again.
func TestRestoredExit_AlreadySold(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := restartedAfterLostExit(t, f, "complete")
	oe.ExecuteSignal(realSig(model.ActionExit))
	if n := f.placedCount(); n != 2 {
		t.Fatalf("%d orders placed, want 2", n)
	}
	if _, ok := entryFor(oe, realSig(model.ActionExit)); ok {
		t.Fatal("position still open")
	}
}

// Nothing was sent before the crash: the exit sells, once.
func TestRestoredExit_SellsWhenNothingWasSent(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := restartedAfterLostExit(t, f, "")
	held(f, "75")
	oe.ExecuteSignal(realSig(model.ActionExit))
	oe.ExecuteSignal(realSig(model.ActionExit))
	if n := f.placedCount(); n != 2 {
		t.Fatalf("%d orders placed, want 2", n)
	}
	if _, ok := entryFor(oe, realSig(model.ActionExit)); ok {
		t.Fatal("position still open")
	}
}

// Another strategy holds the same contract and our lot was already sold:
// its lot must not be sold for us.
func TestRestoredExit_LeavesAnotherStrategysLot(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := restartedAfterLostExit(t, f, "complete")
	other := realSig(model.ActionBuy)
	other.StrategyName = "TG_OTHER"
	oe.storeEntry(other, OrderRecord{OrderID: "X", Symbol: "NIFTY_CE", Token: "111", Quantity: 75, Real: true,
		StrategyName: "TG_OTHER", PositionSide: string(model.SideCall), Timestamp: time.Now()})
	held(f, "75")
	var mu sync.Mutex
	var alerts []string
	oe.SetAlerter(func(m string) { mu.Lock(); alerts = append(alerts, m); mu.Unlock() })
	oe.ExecuteSignal(realSig(model.ActionExit))
	time.Sleep(20 * time.Millisecond) // a retry would have run
	if n := f.placedCount(); n != 2 {
		t.Fatalf("%d orders placed, want 2", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(alerts) == 0 || !strings.Contains(alerts[0], "not sold again") {
		t.Fatalf("alerts %v", alerts)
	}
}

// The order book cannot be read: the exit waits for it, then sells.
func TestRestoredExit_WaitsForTheOrderBook(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := restartedAfterLostExit(t, f, "")
	held(f, "75")
	exitRetryDelays = []time.Duration{40 * time.Millisecond}
	f.mu.Lock()
	f.bookErr = errors.New("timeout")
	f.mu.Unlock()
	oe.ExecuteSignal(realSig(model.ActionExit))
	if n := f.placedCount(); n != 1 {
		t.Fatalf("sold without reading the order book (%d orders)", n)
	}
	f.mu.Lock()
	f.bookErr = nil
	f.mu.Unlock()
	waitFor(t, "the retried exit", func() bool {
		_, ok := entryFor(oe, realSig(model.ActionExit))
		return !ok && f.placedCount() == 2
	})
}
