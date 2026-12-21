package stratengine

import (
	"testing"

	"trading-systemv1/internal/underlying"
)

// BANKNIFTY is a third underlying whose options share NFO with NIFTY's.
// The Telegram path builds a profile + offline resolver for it (no SR).
func TestTGExtras_BankNiftyBuiltFromProfile(t *testing.T) {
	t.Setenv("UNDERLYINGS", "")
	t.Setenv("INDEX_TOKEN", "NSE:99926000,BSE:99919000,NSE:99926009")
	svc := &Service{cfg: Config{Qty: 65}}
	extras := svc.buildTGExtras()
	if len(extras) != 2 || extras[0].prof.Key != "SENSEX" || extras[1].prof.Key != "BANKNIFTY" {
		t.Fatalf("extras = %d", len(extras))
	}
	bn := extras[1]
	if bn.prof.IndexToken != "99926009" || bn.prof.IndexExchange != "NSE" || bn.prof.StrikeStep != 100 {
		t.Fatalf("BANKNIFTY profile: index=%s:%s step=%d", bn.prof.IndexExchange, bn.prof.IndexToken, bn.prof.StrikeStep)
	}
	if svc.extraFor("BANKNIFTY") != bn || svc.extraFor("SENSEX") != extras[0] {
		t.Fatal("extraFor lookup")
	}
	if !svc.isExtraIndex("99926009", "NSE") || svc.isExtraIndex("99926000", "NSE") {
		t.Fatal("isExtraIndex")
	}
	// Each underlying keeps its own picker; NIFTY's is not shared.
	if bn.picker == nil || bn.picker == extras[0].picker {
		t.Fatal("BANKNIFTY picker missing or shared")
	}
	if tgExchType("NFO") != 2 || tgExchType("BFO") != 4 {
		t.Fatal("tgExchType")
	}
}

// A BANKNIFTY TG call routes to the BANKNIFTY index and its lot size.
func TestTGBankNiftyIndexAndQty(t *testing.T) {
	t.Setenv("UNDERLYINGS", "")
	t.Setenv("INDEX_TOKEN", "NSE:99926000,NSE:99926009")
	svc, _ := tgService(&offlineFake{})
	svc.cfg.Qty, svc.cfg.LiveLots = 65, 2
	svc.buildTGExtras()
	if tok, ex := svc.tgIndexOf("BANKNIFTY"); tok != "99926009" || ex != "NSE" {
		t.Fatalf("BANKNIFTY = %s:%s", ex, tok)
	}
	if tok, _ := svc.tgIndexOf("NIFTY"); tok != "99926000" {
		t.Fatalf("NIFTY = %s", tok)
	}
	if got := svc.tgQtyOf(underlying.Get("BANKNIFTY")); got != 60 {
		t.Fatalf("BANKNIFTY qty %d, want 2 lots × 30", got)
	}
}
