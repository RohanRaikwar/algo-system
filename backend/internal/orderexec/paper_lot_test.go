package orderexec

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Paper trades take their size from the instrument master, like real ones.

// lotOf is a Config.LotSizeOf that knows one lot size for every contract.
func lotOf(n int64) func(string) (int64, error) {
	return func(string) (int64, error) { return n, nil }
}

func lostMaster(string) (int64, error) { return 0, errors.New("not in the instrument master") }

func lotSig(symbol string, action model.Action) model.Signal {
	seg, index := "NFO", "99926000"
	switch {
	case strings.HasPrefix(symbol, "SENSEX"):
		seg, index = "BFO", "99919000"
	case strings.HasPrefix(symbol, "BANKNIFTY"):
		index = "99926009"
	}
	return model.Signal{StrategyName: "TG_X", Action: action, Side: model.SideCall,
		Token: index, Exchange: "NSE", FNOToken: seg + ":900", FNOSymbol: symbol}
}

func paperExecutor(t *testing.T, lot func(string) (int64, error)) *OrderExecutor {
	t.Helper()
	t.Setenv("INDEX_TOKEN", "NSE:99926000,BSE:99919000,NSE:99926009")
	oe := NewOrderExecutor(Config{FNOExchange: "NFO", LogPrefix: "[test]", LotSizeOf: lot})
	for _, seg := range []string{"NFO", "BFO"} {
		oe.UpdateLTP(model.Tick{Token: "900", Exchange: seg, Price: 10000})
	}
	return oe
}

func TestPaperSize_FromTheInstrumentMaster(t *testing.T) {
	master := map[string]int64{
		"NIFTY05JAN2726000CE": 65, "BANKNIFTY25JAN2759000CE": 30,
		"SENSEX26DEC83200CE": 20, "SENSEX2710789100CE": 25,
	}
	for symbol, lot := range master {
		for _, lots := range []int64{0, 1, 3} {
			t.Run(fmt.Sprintf("%s/%d", symbol, lots), func(t *testing.T) {
				oe := paperExecutor(t, func(s string) (int64, error) { return master[s], nil })
				buy := lotSig(symbol, model.ActionBuy)
				buy.Lots = lots
				oe.ExecuteSignal(buy)
				want := lot * max(lots, 1) // no lots on the signal: STRAT_LIVE_LOTS, 1
				if e, ok := entryFor(oe, buy); !ok || e.Real || e.Quantity != want {
					t.Fatalf("entry %+v ok=%v, want %d", e, ok, want)
				}
			})
		}
	}
}

func TestPaperSize_UnknownLotRefusesTheBuy(t *testing.T) {
	for _, symbol := range []string{"NIFTY05JAN2726000CE", "BANKNIFTY25JAN2759000CE", "SENSEX2710789100CE"} {
		for _, lots := range []int64{0, 1} {
			oe := paperExecutor(t, lostMaster)
			var why string
			oe.SetEntryDropListener(func(_ model.Signal, reason string) { why = reason })
			var l fillLog
			oe.SetFillListener(l.add)
			buy := lotSig(symbol, model.ActionBuy)
			buy.Lots = lots
			oe.ExecuteSignal(buy)
			if _, ok := entryFor(oe, buy); ok || len(l.get()) != 0 {
				t.Fatalf("%s: bought without a lot size", symbol)
			}
			if !strings.Contains(why, "lot size unknown") {
				t.Fatalf("%s: refused with %q", symbol, why)
			}
		}
	}
}

// The master is lost after the buy: exits still sell what is held.
func TestPaperSize_ExitsNeedNoMaster(t *testing.T) {
	oe := paperExecutor(t, lotOf(65))
	buy, exit := lotSig("NIFTY05JAN2726000CE", model.ActionBuy), lotSig("NIFTY05JAN2726000CE", model.ActionExit)
	buy.Lots = 3
	oe.ExecuteSignal(buy)
	oe.lotSizeOf = lostMaster
	part := exit
	part.ExitLots = 2
	oe.ExecuteSignal(part)
	if e, ok := entryFor(oe, buy); !ok || e.Quantity != 65 {
		t.Fatalf("after a part exit: %+v ok=%v, want 65 left", e, ok)
	}
	oe.ExecuteSignal(exit)
	if _, ok := entryFor(oe, buy); ok {
		t.Fatal("full exit blocked")
	}

	// A trade saved before LotSize existed: sold whole, never blocked.
	oe.storeEntry(buy, OrderRecord{OrderID: "PAPER_old", Symbol: buy.FNOSymbol, Token: buy.FNOToken, Quantity: 195, Price: 10000,
		StrategyName: "TG_X", PositionSide: string(model.SideCall), Timestamp: time.Now()})
	oe.ExecuteSignal(part)
	if _, ok := entryFor(oe, buy); ok {
		t.Fatal("part exit of an older trade blocked")
	}
}
