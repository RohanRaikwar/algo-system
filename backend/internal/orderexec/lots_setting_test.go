package orderexec

import (
	"testing"

	"trading-systemv1/internal/model"
)

// The dashboard's lots per index size paper and real entries; an open trade
// keeps its size and its exit sells what is held.
func TestSetLots_RealPerIndexOpenTradeKeepsItsSize(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 300.0}
	oe := sensexLive(t, f, "SENSEX_SR")
	oe.SetLots(map[string]int64{"NIFTY": 1, "SENSEX": 2})
	oe.ExecuteSignal(sensexSig(model.ActionBuy, model.SideCall))
	oe.ExecuteSignal(realSig(model.ActionBuy))
	if s, n := f.placedAt(0)["quantity"], boughtQty(f, "NIFTY_CE"); s != "40" || n != "75" {
		t.Fatalf("SENSEX %v, NIFTY %v; want 40 and 75", s, n)
	}
	oe.SetLots(map[string]int64{"SENSEX": 5})
	oe.ExecuteSignal(sensexSig(model.ActionExit, model.SideCall))
	last := f.placedAt(f.placedCount() - 1)
	if last["transactiontype"] != "SELL" || last["quantity"] != "40" {
		t.Fatalf("exit %v, want SELL 40", last)
	}
}

func boughtQty(f *fakeAPI, symbol string) any {
	for i := range f.placedCount() {
		if p := f.placedAt(i); p["transactiontype"] == "BUY" && p["tradingsymbol"] == symbol {
			return p["quantity"]
		}
	}
	return nil
}

func TestSetLots_PaperWithoutSignalLots(t *testing.T) {
	oe := paperExecutor(t, lotOf(25))
	oe.SetLots(map[string]int64{"SENSEX": 3})
	buy := lotSig("SENSEX2710789100CE", model.ActionBuy)
	oe.ExecuteSignal(buy)
	if e, _ := entryFor(oe, buy); e.Quantity != 75 {
		t.Fatalf("quantity %d, want 3 lots × 25", e.Quantity)
	}
}
