package orderexec

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// The user acts on the same account from the Angel app while the executor
// holds a real position. brokerNet is what the broker really holds; below
// zero means the contract was sold twice (a naked short).

func phoneExecutor(t *testing.T, modifyStop bool) (*fakeAPI, *OrderExecutor) {
	t.Helper()
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := stopExecutor(t, f)
	oe.cfg.ExitModifiesStop = modifyStop
	oe.ExecuteSignal(realSig(model.ActionBuy))
	if e, ok := entryFor(oe, realSig(model.ActionBuy)); !ok || e.SLOrderID == "" {
		t.Fatalf("setup: entry %+v", e)
	}
	setBrokerQty(f, "111", "75")
	return f, oe
}

// phoneSells is a manual sale in the app: the position book drops to left
// and the order-status socket pushes a SELL the executor never placed.
func phoneSells(f *fakeAPI, oe *OrderExecutor, qty, left string) {
	setBrokerQty(f, "111", left)
	row := map[string]any{"orderid": "PHONE-1", "ordertag": "", "transactiontype": "SELL", "symboltoken": "111",
		"tradingsymbol": "NIFTY_CE", "exchange": "NFO", "orderstatus": "complete", "averageprice": 101.0, "quantity": qty, "filledshares": qty}
	f.setRow(row)
	oe.HandleOrderUpdate(row)
}

// ownSold is how many units our own SELL orders sold.
func ownSold(f *fakeAPI) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for i, p := range f.placed {
		if p["transactiontype"] != "SELL" {
			continue
		}
		for _, r := range f.rows {
			if r["orderid"] == "OID-"+string(rune('1'+i)) && r["orderstatus"] == "complete" {
				n += 75
				if p["quantity"] == "25" {
					n -= 50
				}
			}
		}
	}
	return n
}

func workingStops(f *fakeAPI) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.rows {
		if r["orderstatus"] == "trigger pending" {
			n++
		}
	}
	return n
}

// Sold in the app, then our own exit (stop, target, caller) before the
// reconcile noticed: we must not sell again.
func TestPhone_SoldThenOurExit(t *testing.T) {
	for name, modify := range map[string]bool{"stop modified into exit": true, "cancel then sell": false} {
		t.Run(name, func(t *testing.T) {
			f, oe := phoneExecutor(t, modify)
			phoneSells(f, oe, "75", "0")
			oe.ExecuteSignal(realSig(model.ActionExit))
			if n := ownSold(f); n != 0 {
				t.Fatalf("DOUBLE SELL: broker net %d; calls %v", -n, f.calls())
			}
		})
	}
}

// Sold in the app: our resting stop has nothing left to protect and would
// sell short when the price touches it. It must go at once.
func TestPhone_SoldLeavesNoStop(t *testing.T) {
	f, oe := phoneExecutor(t, true)
	phoneSells(f, oe, "75", "0")
	for i := 0; i < 50 && workingStops(f) > 0; i++ {
		time.Sleep(2 * time.Millisecond)
	}
	if n := workingStops(f); n != 0 {
		t.Fatalf("%d stop still rests on a flat position", n)
	}
}

// Stop cancelled and position sold in the app: no new stop on a flat
// position.
func TestPhone_SoldAndStopCancelled(t *testing.T) {
	f, oe := phoneExecutor(t, true)
	e, _ := entryFor(oe, realSig(model.ActionBuy))
	phoneSells(f, oe, "75", "0")
	f.setRow(map[string]any{"orderid": e.SLOrderID, "orderstatus": "cancelled"})
	oe.SweepProtection()
	if n := workingStops(f); n != 0 {
		t.Fatalf("placed a new stop on a flat position; calls %v", f.calls())
	}
}

// Part sold in the app (50 of 75), then our exit: only 25 are ours to sell.
func TestPhone_PartSoldThenOurExit(t *testing.T) {
	f, oe := phoneExecutor(t, false)
	phoneSells(f, oe, "50", "25")
	oe.ExecuteSignal(realSig(model.ActionExit))
	if n := ownSold(f); n != 25 {
		t.Fatalf("sold %d, broker held 25: net %d", n, 25-n)
	}
}

// Only the stop cancelled in the app, still holding: protected again.
func TestPhone_StopCancelledStillHeld(t *testing.T) {
	f, oe := phoneExecutor(t, true)
	e, _ := entryFor(oe, realSig(model.ActionBuy))
	f.setRow(map[string]any{"orderid": e.SLOrderID, "orderstatus": "cancelled"})
	oe.SweepProtection()
	if n := workingStops(f); n != 1 {
		t.Fatalf("%d stops, want a new one", n)
	}
}

// Sold in the app and two reconcile passes later: closed, stop cancelled,
// and a later exit or repeated exit sends nothing.
func TestPhone_SoldReconciledThenExit(t *testing.T) {
	f, oe := phoneExecutor(t, true)
	phoneSells(f, oe, "75", "0")
	_, _ = oe.ReconcileAndFix()
	_, _ = oe.ReconcileAndFix()
	n := len(f.calls())
	oe.ExecuteSignal(realSig(model.ActionExit))
	if _, ok := entryFor(oe, realSig(model.ActionBuy)); ok || workingStops(f) != 0 || len(f.calls()) != n || ownSold(f) != 0 {
		t.Fatalf("tracked=%v stops=%d calls %v", ok, workingStops(f), f.calls())
	}
}

// Our exit order cancelled in the app: the retry reads the broker first. It
// sells when still held, and not when the user sold meanwhile.
func TestPhone_ExitCancelledRetry(t *testing.T) {
	for _, c := range []struct {
		held string
		sold int
	}{{"75", 75}, {"0", 0}} {
		f, oe := phoneExecutor(t, false)
		sig := realSig(model.ActionExit)
		key := oe.positionKey(sig)
		oe.applyExitResult(sig, "OID-X", fillResult{Status: "cancelled"})
		setBrokerQty(f, "111", c.held)
		kl := oe.keyLock(key)
		kl.Lock()
		oe.retryExitLocked(sig, 1)
		kl.Unlock()
		if n := ownSold(f); n != c.sold {
			t.Fatalf("held %s: sold %d, want %d; calls %v", c.held, n, c.sold, f.calls())
		}
	}
}

// Our waiting BUY cancelled in the app: forgotten, and nothing is sold.
func TestPhone_BuyCancelled(t *testing.T) {
	f := &fakeAPI{autoStatus: "open"}
	oe := stopExecutor(t, f)
	oe.UpdateLTP(model.Tick{Token: "111", Price: 12100})
	oe.ExecuteSignal(restingSig())
	if f.placedCount() != 1 {
		t.Fatalf("setup: %v", f.calls())
	}
	row := map[string]any{"orderid": "OID-1", "ordertag": f.placedAt(0)["ordertag"], "orderstatus": "cancelled", "filledshares": "0"}
	f.setRow(row)
	oe.HandleOrderUpdate(row)
	waitFor(t, "entry dropped", func() bool { _, ok := entryFor(oe, realSig(model.ActionBuy)); return !ok })
	oe.ExecuteSignal(realSig(model.ActionExit))
	if c := strings.Join(f.calls(), ","); strings.Contains(c, "SELL") {
		t.Fatalf("sold what was never bought: %s", c)
	}
}
