package stratengine

import (
	"context"
	"testing"
	"time"

	"trading-systemv1/internal/strategy"
)

// A Telegram call arrives with its contract already resolved (FNOToken set);
// signalContract returns that token for the entry and for the exit.
func TestSignalContract_UsesSignalFNOToken(t *testing.T) {
	svc := &Service{}
	now := time.Now()

	buy := strategy.Signal{
		Action: strategy.ActionBuy, Side: strategy.SideCall,
		Token: "99926000", Exchange: "NSE", FNOToken: "45001", StrategyName: "TG_LIVELONG",
	}
	if tok, ok := svc.signalContract(context.Background(), buy, now); !ok || tok != "45001" {
		t.Fatalf("buy: got (%q, %v), want (45001, true)", tok, ok)
	}

	exit := buy
	exit.Action = strategy.ActionExit
	if tok, ok := svc.signalContract(context.Background(), exit, now); !ok || tok != "45001" {
		t.Fatalf("exit: got (%q, %v), want (45001, true)", tok, ok)
	}
}

// An entry that resolved no contract (no FNOToken) buys nothing.
func TestSignalContract_NoContractRefusesEntry(t *testing.T) {
	svc := &Service{}
	buy := strategy.Signal{
		Action: strategy.ActionBuy, Side: strategy.SideCall,
		Token: "99926000", Exchange: "NSE", StrategyName: "TG_LIVELONG",
	}
	if _, ok := svc.signalContract(context.Background(), buy, time.Now()); ok {
		t.Fatal("entry with no resolved contract should be refused")
	}
}
