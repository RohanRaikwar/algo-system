package orderexec

import (
	"errors"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// A real sell must not give up: these tests cover a sell that hangs at the
// broker and a sell that fails again and again.

func fastPersist(t *testing.T, quick int) {
	t.Helper()
	d, s, r := exitRetryDelays, exitRetrySlow, sellRepriceEvery
	exitRetryDelays = make([]time.Duration, quick)
	for i := range exitRetryDelays {
		exitRetryDelays[i] = time.Millisecond
	}
	exitRetrySlow, sellRepriceEvery = 2*time.Millisecond, 2*time.Millisecond
	t.Cleanup(func() { exitRetryDelays, exitRetrySlow, sellRepriceEvery = d, s, r })
}

func isOpen(oe *OrderExecutor) bool { _, ok := entryFor(oe, realSig(model.ActionBuy)); return ok }

func setStatus(f *fakeAPI, s string) { f.mu.Lock(); f.autoStatus = s; f.mu.Unlock() }

func setPlaceErrs(f *fakeAPI, n int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.placeErr = make([]error, len(f.placed)+n)
	for i := len(f.placed); i < len(f.placeErr); i++ {
		f.placeErr[i] = err
	}
}

func TestExitSchedule_Every2sFor2Minutes(t *testing.T) {
	var total time.Duration
	for _, d := range exitRetryDelays {
		if d != 2*time.Second {
			t.Fatalf("quick retry after %s, want 2s", d)
		}
		total += d
	}
	if total != 2*time.Minute || sellRepriceEvery != 2*time.Second {
		t.Fatalf("quick phase %s, re-price every %s", total, sellRepriceEvery)
	}
}

// The last inline step is a LIMIT 5 % under the bid, not MARKET.
func TestStuckSell_DeepLimitNotMarket(t *testing.T) {
	fastPersist(t, 1)
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := chaseExecutor(t, f)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	setStatus(f, "open")
	f.mu.Lock()
	f.fillAfterModifies = 1
	f.mu.Unlock()
	oe.ExecuteSignal(realSig(model.ActionExit))
	m := f.modifies()
	if len(m) != 1 || m[0]["ordertype"] != "LIMIT" || m[0]["price"] != "95.00" {
		t.Fatalf("modifies %v, want one LIMIT at 95.00", m)
	}
	if isOpen(oe) {
		t.Fatal("position open after the sell filled")
	}
}

// A sell still open keeps following a falling price until it fills.
func TestStuckSell_FollowsFallingPrice(t *testing.T) {
	fastPersist(t, 1)
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := chaseExecutor(t, f)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	setStatus(f, "open")
	oe.ExecuteSignal(realSig(model.ActionExit))
	if !isOpen(oe) {
		t.Fatal("setup: the sell should hang")
	}
	oe.UpdateLTP(model.Tick{Token: "111", Price: 8000})
	waitFor(t, "a price under the new market", func() bool {
		m := f.modifies()
		return len(m) > 0 && m[len(m)-1]["price"] == "76.00"
	})
	n := len(f.modifies())
	time.Sleep(15 * time.Millisecond)
	if len(f.modifies()) != n {
		t.Fatal("re-priced again at an unchanged price")
	}
	f.setRow(map[string]any{"orderid": "OID-2", "orderstatus": "complete", "averageprice": 80.0, "filledshares": "75"})
	waitFor(t, "close", func() bool { return !isOpen(oe) })
	oe.UpdateLTP(model.Tick{Token: "111", Price: 5000})
	n = len(f.modifies())
	time.Sleep(15 * time.Millisecond)
	if len(f.modifies()) != n || f.placedCount() != 2 {
		t.Fatal("orders sent after the position closed")
	}
}

// A sell that fails more often than the quick retries still goes on, with
// one alert when it fails and one when the quick phase ends.
func TestFailedSell_KeepsTrying(t *testing.T) {
	fastPersist(t, 3)
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	setBrokerQty(f, "111", "75")
	oe := liveExecutor(t, f)
	alerts := alertSink(oe)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	setPlaceErrs(f, 8, errors.New("AB2001 exchange busy"))
	oe.ExecuteSignal(realSig(model.ActionExit))
	waitFor(t, "the sell after 8 failures", func() bool { return !isOpen(oe) })
	if got := alerts(); strings.Count(got, "EXIT FAILED") != 1 || strings.Count(got, "still not done") != 1 {
		t.Fatalf("alerts %q", got)
	}
}

func TestFailedSell_StopsWhenMarketCloses(t *testing.T) {
	fastPersist(t, 3)
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	setBrokerQty(f, "111", "75")
	oe := liveExecutor(t, f)
	alerts := alertSink(oe)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	oe.SetMarketOpen(func() bool { return false })
	setPlaceErrs(f, 1, errors.New("AB2001 market closed"))
	oe.ExecuteSignal(realSig(model.ActionExit))
	n := f.placedCount()
	waitFor(t, "the closing alert", func() bool { return strings.Contains(alerts(), "market closed with") })
	time.Sleep(15 * time.Millisecond)
	if f.placedCount() != n || !isOpen(oe) {
		t.Fatal("sold after the close, or forgot the position")
	}
}

// No broker session when the exit comes: it is sent once there is one.
func TestFailedSell_NoSession(t *testing.T) {
	fastPersist(t, 3)
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	setBrokerQty(f, "111", "75")
	oe := liveExecutor(t, f)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	session := func(ok bool) { oe.mu.Lock(); oe.sessionOK = ok; oe.mu.Unlock() }
	session(false)
	oe.ExecuteSignal(realSig(model.ActionExit))
	time.Sleep(10 * time.Millisecond)
	if f.placedCount() != 1 {
		t.Fatal("sent without a session")
	}
	session(true)
	waitFor(t, "the sell", func() bool { return !isOpen(oe) })
}

// "Position flat" while Angel still holds it: tried again.
func TestFailedSell_FlatButHeld(t *testing.T) {
	fastPersist(t, 3)
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	setBrokerQty(f, "111", "75")
	oe := liveExecutor(t, f)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	setPlaceErrs(f, 1, errors.New("AB1018 No Holdings Available"))
	oe.ExecuteSignal(realSig(model.ActionExit))
	waitFor(t, "the sell", func() bool { return !isOpen(oe) })
	if f.placedCount() < 3 {
		t.Fatalf("placed %d, want BUY, refused SELL, SELL", f.placedCount())
	}
}

// One flat reading may be Angel's late position list: it needs a second.
func TestFailedSell_OneFlatReadingIsNotEnough(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := stopExecutor(t, f) // retries do not fire by themselves
	oe.ExecuteSignal(realSig(model.ActionBuy))
	setBrokerQty(f, "111", "0")
	sig := realSig(model.ActionExit)
	retry := func() {
		kl := oe.keyLock(oe.positionKey(sig))
		kl.Lock()
		oe.retryExitLocked(sig, 1)
		kl.Unlock()
	}
	oe.scheduleExitRetry(sig)
	retry()
	if !isOpen(oe) {
		t.Fatal("closed on one flat reading")
	}
	retry()
	if isOpen(oe) || f.placedCount() != 2 {
		t.Fatalf("open=%v placed=%d, want closed with no SELL", isOpen(oe), f.placedCount())
	}
}

// A retry left over from a closed trade must not sell the next one.
func TestFailedSell_OldRetryLeavesNewTrade(t *testing.T) {
	fastPersist(t, 1)
	exitRetryDelays = []time.Duration{20 * time.Millisecond}
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	setBrokerQty(f, "111", "75")
	oe := liveExecutor(t, f)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	sig := realSig(model.ActionExit)
	oe.scheduleExitRetry(sig)
	oe.scheduleExitRetry(sig) // one timer only
	oe.finalizeExit(sig)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	n := f.placedCount()
	time.Sleep(50 * time.Millisecond)
	if !isOpen(oe) || f.placedCount() != n {
		t.Fatal("an old retry sold the new trade")
	}
}

// A sell still open when the server restarts follows the price again.
func TestStuckSell_AfterRestart(t *testing.T) {
	for _, id := range []string{"OID-9", "tag:k1"} {
		fastPersist(t, 1)
		f := &fakeAPI{}
		oe := chaseExecutor(t, f)
		s := realSig(model.ActionBuy)
		oe.storeEntry(s, OrderRecord{OrderID: "OID-1", Symbol: "NIFTY_CE", Token: "111", Quantity: 75, Price: 10000, Real: true,
			ExitOrderID: id, Timestamp: time.Now(), StrategyName: s.StrategyName, PositionSide: string(s.Side)})
		f.setRow(map[string]any{"orderid": "OID-9", "ordertag": "k1", "variety": "STOPLOSS", "orderstatus": "open"})
		oe.ResumeSettlement()
		waitFor(t, "a re-price of the restored sell "+id, func() bool {
			m := f.modifies()
			return len(m) > 0 && m[0]["orderid"] == "OID-9" && m[0]["variety"] == stopVariety && m[0]["price"] == "95.00"
		})
		f.setRow(map[string]any{"orderid": "OID-9", "ordertag": "k1", "orderstatus": "complete", "averageprice": 99.0, "filledshares": "75"})
		waitFor(t, "close", func() bool { return !isOpen(oe) })
	}
}
