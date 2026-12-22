package orderexec

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"trading-systemv1/internal/model"
)

func tgBuy(n int, token string) model.Signal {
	return model.Signal{StrategyName: fmt.Sprintf("TG_%d", n), Action: model.ActionBuy, Side: model.SideCall,
		Token: "99926000", Exchange: "NSE", FNOToken: token, FNOSymbol: "NIFTY" + token + "CE", Price: 10000}
}

func openTrades(oe *OrderExecutor) int {
	oe.mu.RLock()
	defer oe.mu.RUnlock()
	return len(oe.entryOrders)
}

// Many channels buying at once never pass an account limit, each refused
// strategy is told, and exits always pass.
func TestAccountLimits(t *testing.T) {
	for _, c := range []struct {
		name         string
		open, same   int64
		sameContract bool
		want         int
	}{
		{"off", 0, 0, true, 10},
		{"open trades", 3, 0, false, 3},
		{"same contract", 0, 2, true, 2},
		{"other contracts", 0, 2, false, 10},
	} {
		oe := exitTestExecutor(10)
		oe.cfg.MaxOpenTrades, oe.cfg.MaxSameContract = c.open, c.same
		var d drops
		oe.SetEntryDropListener(d.listen)
		buy := func(i int) model.Signal {
			if c.sameContract {
				return tgBuy(i, "500")
			}
			return tgBuy(i, fmt.Sprint(500+i))
		}
		var wg sync.WaitGroup
		for i := range 10 {
			wg.Add(1)
			go func() { defer wg.Done(); oe.ExecuteSignal(buy(i)) }()
		}
		wg.Wait()
		if n := openTrades(oe); n != c.want || d.n() != 10-c.want {
			t.Fatalf("%s: %d open, %d refused, want %d open", c.name, n, d.n(), c.want)
		}
		for _, why := range d.why {
			if !strings.Contains(why, "account limit") {
				t.Fatalf("%s: refused for %q", c.name, why)
			}
		}
		for i := range 10 {
			s := buy(i)
			s.Action = model.ActionExit
			oe.ExecuteSignal(s)
		}
		if n := openTrades(oe); n != 0 {
			t.Fatalf("%s: %d trades left after the exits", c.name, n)
		}
	}
}

// Paper trades take no real slot.
func TestAccountLimitPaperAndRealApart(t *testing.T) {
	oe := exitTestExecutor(10)
	oe.cfg.MaxOpenTrades = 1
	oe.ExecuteSignal(tgBuy(1, "500"))
	oe.mu.Lock()
	defer oe.mu.Unlock()
	if oe.accountLimit("501", "X", false) == "" || oe.accountLimit("501", "X", true) != "" {
		t.Fatal("paper and real counted together")
	}
}
