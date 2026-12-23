package orderexec

import (
	"errors"
	"strings"
	"testing"

	"trading-systemv1/internal/model"
)

// No money: the margin pre-check refuses the BUY and tells the strategy,
// so it does not follow a trade nothing holds.
func TestNoMoney_MarginShortTellsStrategy(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0, rmsNet: "1000.00"}
	oe := liveExecutor(t, f)
	oe.cfg.MarginBufferPct = 10
	var d drops
	oe.SetEntryDropListener(d.listen)
	oe.UpdateLTP(model.Tick{Token: "111", Price: 10000})
	if err := oe.RefreshMargin(); err != nil {
		t.Fatal(err)
	}
	oe.ExecuteSignal(realSig(model.ActionBuy))
	if f.placedCount() != 0 {
		t.Fatal("BUY sent without margin")
	}
	if d.n() != 1 || !strings.Contains(d.why[0], "not enough margin") {
		t.Fatalf("drops %v, want one margin refusal", d.why)
	}
}

// No money, margin unknown: Angel rejects the order. The strategy hears the
// broker's words, the executor holds no entry, and the breaker is not
// tripped (a rejection is not a broker fault).
func TestNoMoney_BrokerRejectionTellsStrategy(t *testing.T) {
	f := &fakeAPI{placeErr: []error{errors.New("place order failed: RMS: Insufficient funds")}}
	oe := liveExecutor(t, f)
	var d drops
	var a alerts
	oe.SetEntryDropListener(d.listen)
	oe.SetAlerter(a.add)
	oe.UpdateLTP(model.Tick{Token: "111", Price: 10000})
	buy := realSig(model.ActionBuy)
	oe.ExecuteSignal(buy)
	if d.n() != 1 || !strings.Contains(d.why[0], "Insufficient funds") || !strings.Contains(d.why[0], "broker rejected") {
		t.Fatalf("drops %v, want one broker rejection with its text", d.why)
	}
	if got := a.list(); len(got) == 0 || !strings.Contains(strings.Join(got, "|"), "Insufficient funds") {
		t.Fatalf("alerts %v", got)
	}
	if _, ok := oe.entry(oe.positionKey(buy)); ok {
		t.Fatal("entry kept after a rejected BUY")
	}
	if oe.cb.Failures() != 0 {
		t.Fatalf("breaker failures %d, a rejection must not count", oe.cb.Failures())
	}
}
