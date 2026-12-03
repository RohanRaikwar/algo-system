package stratengine

import (
	"context"
	"testing"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/portfolio"
	"trading-systemv1/internal/strategy"
)

// Dec 3: a Telegram BUY filled below the call's entry (early fill). The
// fill report runs under the executor's position lock, and tgFilled
// lowered the exchange stop through LowerStopAfterFill, which takes the
// same lock: the channel's order worker hung, so its exit, its next calls
// and the EOD sweep never ran. The fill path must not re-enter the lock.
func TestTGEarlyFillDoesNotWedgeExecutor(t *testing.T) {
	now := time.Date(2026, 12, 3, 9, 54, 0, 0, markethours.IST)
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.liveOrdersView = liveOrdersView{liveOrders: make(map[string]*liveOrderRuntime)}
	svc.pnlTracker = portfolio.NewPnLTracker()
	svc.orderExecutor.SetFillListener(svc.onFill)
	if _, err := svc.armTGSignal(context.Background(), tgCall(now), now); err != nil {
		t.Fatal(err)
	}
	tg := svc.tgByName(strategy.TelegramSignalName)
	buy := tg.OnTick(model.Tick{Exchange: "NFO", Token: "CE24500", Price: 12000, EventTS: now})
	if buy == nil {
		t.Fatal("no entry")
	}
	// The paper fill comes in 5.00 below the call's entry 120.00.
	svc.orderExecutor.UpdateLTP(model.Tick{Token: "CE24500", Price: 11500})

	run := func(what string, sig strategy.Signal) {
		t.Helper()
		done := make(chan struct{})
		go func() { svc.orderExecutor.ExecuteSignal(sig); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: executor hung (position lock re-entered from the fill path)", what)
		}
	}
	run("early-fill BUY", *buy)
	if p := tg.Position(); p == nil || !p.StopLowered {
		t.Fatalf("early fill not applied: %+v", p)
	}
	exit := tg.ExitRequested(strategy.SideCall, "", "MANUAL EXIT")
	if exit == nil {
		t.Fatal("no exit")
	}
	run("exit", *exit)
	if _, ok := svc.orderExecutor.GetEntryOrder(strategy.TelegramSignalName, strategy.SideCall); ok {
		t.Fatal("position still held after the exit")
	}
}
