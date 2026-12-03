package portfolio

import "testing"

// Dec 3: TG_INDIAN_OPERATOR bought NIFTY 25650PE at 183.75 while another
// strategy held a NIFTY option at 216.10, both booked on the index token.
// With one shared basis the +8.8 pt trade showed −₹1530.75; per strategy
// it books +₹1716.
func TestCostBasisPerStrategy(t *testing.T) {
	p := NewPnLTracker()
	idx := func(s, a string, qty, price int64) Trade {
		return Trade{StrategyName: s, Exchange: "NSE", Token: "99926000", Action: a, Qty: qty, Price: price}
	}
	p.RecordTrade(idx("TG_OTHER", "BUY", 195, 21610))
	p.RecordTrade(idx("TG_INDIAN_OPERATOR_LIVE", "BUY", 195, 18375))
	if r := p.RecordTrade(idx("TG_INDIAN_OPERATOR_LIVE", "SELL", 195, 19255)); r != 880*195 {
		t.Fatalf("realized %d, want %d", r, 880*195)
	}
	if r := p.RecordTrade(idx("TG_OTHER", "SELL", 195, 21710)); r != 100*195 {
		t.Fatalf("other realized %d, want %d", r, 100*195)
	}
	prices := map[string]int64{"NSE:99926000": 20000}
	if s := p.GetSummary(prices); s.OpenPositions != 0 {
		t.Fatalf("open %d", s.OpenPositions)
	}
}

// A position opened before the per-strategy key (restored snapshot keyed
// "exchange:token") still closes against its entry.
func TestCostBasisLegacyKeyCloses(t *testing.T) {
	p := NewPnLTracker()
	p.costBasis["NSE:99926000"] = costEntry{Qty: 65, AvgPrice: 10000}
	r := p.RecordTrade(Trade{StrategyName: "TG_A", Exchange: "NSE", Token: "99926000", Action: "SELL", Qty: 65, Price: 10500})
	if r != 500*65 || p.costBasis["NSE:99926000"].Qty != 0 {
		t.Fatalf("realized %d, basis %+v", r, p.costBasis)
	}
	// Unrealized still prices the per-strategy key by its instrument.
	p.RecordTrade(Trade{StrategyName: "TG_A", Exchange: "NSE", Token: "99926000", Action: "BUY", Qty: 65, Price: 10000})
	if u := p.GetUnrealizedPnL(map[string]int64{"NSE:99926000": 10100}); u != 100*65 {
		t.Fatalf("unrealized %d", u)
	}
}
