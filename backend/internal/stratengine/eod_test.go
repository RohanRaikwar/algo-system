package stratengine

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/orderexec"
	"trading-systemv1/internal/strategy"
)

func istAt(h, m, s int) time.Time {
	return time.Date(2026, 9, 23, h, m, s, 0, ist)
}

func TestNextEODRun(t *testing.T) {
	svc := &Service{}
	cut := istAt(15, 29, 30)
	// Before the cut: scheduled for today 15:29:30.
	if got := svc.nextEODRun(istAt(11, 0, 0)); !got.Equal(cut) {
		t.Errorf("before cut: %v, want today 15:29:30", got)
	}
	// Between cut and 15:30 close: run immediately, don't skip today.
	if got := svc.nextEODRun(istAt(15, 29, 45)); !got.Equal(istAt(15, 29, 45)) {
		t.Errorf("inside window: %v, want immediately", got)
	}
	// After close: tomorrow's cut.
	if got := svc.nextEODRun(istAt(16, 0, 0)); !got.Equal(cut.AddDate(0, 0, 1)) {
		t.Errorf("after close: %v, want tomorrow 15:29:30", got)
	}
}

// A position the executor holds but no strategy knows about (restored after
// a crash, or left by a failed exit) is still cut at the EOD flatten.
func TestRunEODExit_SweepsExecutorEntries(t *testing.T) {
	oldSweep := eodSweepDelay
	eodSweepDelay = time.Millisecond
	defer func() { eodSweepDelay = oldSweep }()

	oe := orderexec.NewOrderExecutor(orderexec.Config{
		LotSizeOf: lotOf(1), CallFNOToken: "111", CallFNOSymbol: "NIFTY_CE", FNOExchange: "NFO", LogPrefix: "[test]",
	})
	oe.ExecuteSignal(strategy.Signal{StrategyName: "NIFTY50_FNO", Action: strategy.ActionBuy, Side: strategy.SideCall, Token: "99926000", Exchange: "NSE"})

	var mu sync.Mutex
	var dispatched []strategy.Signal
	svc := &Service{orderExecutor: oe, tfEngine: strategy.NewTFEngine(10)}
	svc.orderRunner = func(_ context.Context, s strategy.Signal) {
		mu.Lock()
		dispatched = append(dispatched, s)
		mu.Unlock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	svc.runEODExit(ctx)

	waitUntil(t, "sweep exit dispatched", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(dispatched) == 1
	})
	mu.Lock()
	got := dispatched[0]
	mu.Unlock()
	if got.Action != strategy.ActionExit || got.StrategyName != "NIFTY50_FNO" || got.Side != strategy.SideCall || got.Token != "99926000" {
		t.Fatalf("sweep dispatched %+v, want EXIT NIFTY50_FNO CALL on index token", got)
	}
	if !strings.Contains(got.Reason, "EOD flatten") {
		t.Fatalf("exit reason %q, want EOD flatten", got.Reason)
	}
}
