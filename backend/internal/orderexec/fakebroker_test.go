package orderexec

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// fakeAPI is a scripted broker. Orders are recorded; the order book is
// whatever rows the test puts in it.
type fakeAPI struct {
	mu        sync.Mutex
	placed    []map[string]any
	placeErr  []error          // per call; nil = accepted
	placeGate chan struct{}    // if set, PlaceOrder blocks until closed
	rows      []map[string]any // order book rows
	bookErr   error
	gttNext   int
	gttMade   []string
	gttCancel []string
	positions []map[string]any

	// autoStatus, when set, adds an order-book row for each accepted order.
	autoStatus string
	autoAvg    float64
	autoFilled string // filledshares for auto rows; "" = omit

	bookStatusFalse bool // OrderBook replies {"status":false} (Angel AB1004 style)

	cancelErr   []error // per GTTCancelRule call; nil = success
	cancelCalls int

	orderCancels     []string // CancelOrder calls (order ids)
	cancelOrderErr   error    // CancelOrder transport error
	cancelLeavesOpen bool     // CancelOrder accepted but the row stays open
	modified         []map[string]any
	seq              []string // place/cancel calls in order

	fillAfterModifies int // a resting order fills (at its price) on this many re-prices; 0 = never

	bookReads int // OrderBook calls

	rmsNet string // RMSLimit "net" in rupees
	rmsErr error
}

func (f *fakeAPI) PlaceOrder(p map[string]any) (string, error) {
	if f.placeGate != nil {
		<-f.placeGate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	i := len(f.placed)
	f.placed = append(f.placed, p)
	f.seq = append(f.seq, fmt.Sprintf("place:%v:%v", p["variety"], p["transactiontype"]))
	if i < len(f.placeErr) && f.placeErr[i] != nil {
		return "", f.placeErr[i]
	}
	id := fmt.Sprintf("OID-%d", i+1)
	if p["variety"] == stopVariety {
		// A protective stop rests until triggered or cancelled.
		f.rows = append(f.rows, map[string]any{"orderid": id, "ordertag": p["ordertag"], "orderstatus": "trigger pending"})
		return id, nil
	}
	if f.autoStatus != "" {
		row := map[string]any{"orderid": id, "ordertag": p["ordertag"], "orderstatus": f.autoStatus, "averageprice": f.autoAvg}
		if f.autoFilled != "" {
			row["filledshares"] = f.autoFilled
		}
		f.rows = append(f.rows, row)
	}
	return id, nil
}

func (f *fakeAPI) OrderBook() (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bookReads++
	if f.bookErr != nil {
		return nil, f.bookErr
	}
	if f.bookStatusFalse {
		return map[string]any{"status": false, "message": "Something Went Wrong", "errorcode": "AB1004", "data": nil}, nil
	}
	data := make([]any, len(f.rows))
	for i, r := range f.rows {
		cp := make(map[string]any, len(r))
		for k, v := range r {
			cp[k] = v
		}
		data[i] = cp
	}
	return map[string]any{"status": true, "data": data}, nil
}

func (f *fakeAPI) Position() (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data := make([]any, len(f.positions))
	for i, r := range f.positions {
		data[i] = r
	}
	return map[string]any{"status": true, "data": data}, nil
}

func (f *fakeAPI) GTTCreateRule(p map[string]any) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gttNext++
	id := fmt.Sprintf("GTT-%d", f.gttNext)
	f.gttMade = append(f.gttMade, id)
	return id, nil
}

func (f *fakeAPI) GTTCancelRule(p map[string]any) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.cancelCalls
	f.cancelCalls++
	if i < len(f.cancelErr) && f.cancelErr[i] != nil {
		return nil, f.cancelErr[i]
	}
	f.gttCancel = append(f.gttCancel, fmt.Sprint(p["id"]))
	return map[string]any{"status": true}, nil
}

// CancelOrder cancels a resting order: an order already complete,
// cancelled or rejected refuses, like Angel One.
func (f *fakeAPI) CancelOrder(orderID, variety string) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orderCancels = append(f.orderCancels, orderID)
	f.seq = append(f.seq, "cancel:"+orderID)
	if f.cancelOrderErr != nil {
		return nil, f.cancelOrderErr
	}
	for i, r := range f.rows {
		if r["orderid"] != orderID {
			continue
		}
		switch r["orderstatus"] {
		case "complete", "cancelled", "rejected":
			return map[string]any{"status": false, "message": "order already " + fmt.Sprint(r["orderstatus"])}, nil
		}
		if !f.cancelLeavesOpen {
			cp := map[string]any{}
			for k, v := range r {
				cp[k] = v
			}
			cp["orderstatus"] = "cancelled"
			f.rows[i] = cp
		}
		return map[string]any{"status": true}, nil
	}
	return map[string]any{"status": false, "message": "order not found"}, nil
}

func (f *fakeAPI) ModifyOrder(p map[string]any) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.modified = append(f.modified, p)
	f.seq = append(f.seq, fmt.Sprintf("modify:%v:%v", p["ordertype"], p["price"]))
	for i, r := range f.rows {
		if r["orderid"] != p["orderid"] {
			continue
		}
		switch r["orderstatus"] {
		case "complete", "cancelled", "rejected":
			return map[string]any{"status": false, "message": "order already " + fmt.Sprint(r["orderstatus"])}, nil
		}
		cp := map[string]any{}
		for k, v := range r {
			cp[k] = v
		}
		cp["modifies"], _ = cp["modifies"].(int)
		cp["modifies"] = cp["modifies"].(int) + 1
		switch {
		case p["ordertype"] == "MARKET":
			cp["orderstatus"], cp["averageprice"] = "complete", f.autoAvg
		case f.fillAfterModifies > 0 && cp["modifies"].(int) >= f.fillAfterModifies:
			cp["orderstatus"], cp["averageprice"] = "complete", p["price"]
		}
		f.rows[i] = cp
		return map[string]any{"status": true}, nil
	}
	return map[string]any{"status": false, "message": "order not found"}, nil
}

func (f *fakeAPI) RMSLimit() (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rmsErr != nil {
		return nil, f.rmsErr
	}
	return map[string]any{"status": true, "data": map[string]any{"net": f.rmsNet}}, nil
}

func (f *fakeAPI) modifies() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.modified...)
}

// placedStops returns the protective stop orders placed so far.
func (f *fakeAPI) placedStops() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, p := range f.placed {
		if p["variety"] == stopVariety {
			out = append(out, p)
		}
	}
	return out
}

// setRow upserts an order-book row by orderid.
func (f *fakeAPI) setRow(row map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, r := range f.rows {
		if r["orderid"] == row["orderid"] {
			f.rows[i] = row
			return
		}
	}
	f.rows = append(f.rows, row)
}

func (f *fakeAPI) placedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.placed)
}

func (f *fakeAPI) placedAt(i int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.placed[i]
}

func (f *fakeAPI) cancelled() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.gttCancel...)
}

// liveExecutor returns an executor wired to fake with a live session and
// fast polling so async paths finish within the test.
func liveExecutor(t *testing.T, fake *fakeAPI) *OrderExecutor {
	t.Helper()
	oldLookup, oldFill, oldEvery, oldTries := defaultLookupDelays, defaultFillPollDelays, asyncPollEvery, asyncPollTries
	defaultLookupDelays = []time.Duration{0}
	defaultFillPollDelays = []time.Duration{0}
	asyncPollEvery, asyncPollTries = time.Millisecond, 50
	oldBookMin := orderBookMinInterval
	orderBookMinInterval = 0
	t.Cleanup(func() { orderBookMinInterval = oldBookMin })
	t.Cleanup(func() {
		defaultLookupDelays, defaultFillPollDelays, asyncPollEvery, asyncPollTries = oldLookup, oldFill, oldEvery, oldTries
	})

	oe := NewOrderExecutor(Config{
		LotSizeOf:        lotOf(75),
		CallFNOToken:     "111",
		CallFNOSymbol:    "NIFTY_CE",
		PutFNOToken:      "222",
		PutFNOSymbol:     "NIFTY_PE",
		FNOExchange:      "NFO",
		FNOOrderType:     "MARKET",
		FNOProductType:   "INTRADAY",
		FNOStopLossPaise: 1000,
		GTTTargetBps:     150,
		LiveStrategies:   []string{"NIFTY50_FNO"},
		LogPrefix:        "[test]",
		RLMaxOrders:      100,
		RLWindow:         time.Minute,
	})
	oe.lotSizeOf = func(string) (int64, error) { return 75, nil }
	// Exit retries outlive a test: stop them, and let one in progress end,
	// before the timing variables are put back.
	t.Cleanup(func() {
		oe.Shutdown()
		kl := oe.keyLock(oe.positionKey(realSig(model.ActionExit)))
		kl.Lock()
		defer kl.Unlock()
	})
	oe.mu.Lock()
	oe.api = fake
	oe.live = true
	oe.sessionOK = true
	oe.mu.Unlock()
	return oe
}

func realSig(action model.Action) model.Signal {
	return model.Signal{StrategyName: "NIFTY50_FNO", Action: action, Side: model.SideCall, Token: "99926000", Exchange: "NSE", Qty: 75}
}

func entryFor(oe *OrderExecutor, s model.Signal) (OrderRecord, bool) {
	oe.mu.RLock()
	defer oe.mu.RUnlock()
	r, ok := oe.entryOrders[oe.positionKey(s)]
	return r, ok
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}
