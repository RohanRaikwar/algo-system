package stratengine

import (
	"context"
	"net"
	"testing"
	"time"

	"trading-systemv1/internal/model"
	redisstore "trading-systemv1/internal/store/redis"
	"trading-systemv1/internal/strategy"
)

// A Redis that accepts connections and never answers must not delay a stop:
// the dashboard's live orders are written off the tick path.
func TestTickRouterNeverWaitsForRedis(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			if _, err := l.Accept(); err != nil {
				return
			}
		}
	}()
	svc, tg, _, now := pastService(t, false, func() ([]int64, error) { return nil, nil })
	svc.cfg.TGPastCheck = false // no background work while the test swaps Redis
	if _, err := svc.armTGSignal(context.Background(), tgCall(now), now); err != nil {
		t.Fatal(err)
	}
	svc.tfEngine.Register(tg)
	tg.OnTick(pastTick(12100, now))
	tg.FillEntry(strategy.SideCall, 12100)
	tok := tg.Position().Arm.FNOToken
	svc.redisWriter = redisstore.NewUnchecked(redisstore.WriterConfig{Addr: l.Addr().String()})
	svc.tickCh = make(chan model.Tick, 8)
	svc.liveOrders = map[string]*liveOrderRuntime{"x": {StrategyName: tg.Name(), Side: strategy.SideCall, Token: tok, EntryPrice: 12100}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ticks := make(chan model.Tick, 8)
	go svc.tickRouterLoop(ctx, ticks)
	go svc.tfEngine.RunTicks(ctx, ticks)
	svc.tickCh <- pastTick(12000, now)
	svc.tickCh <- pastTick(9900, now) // the call's stop is 100
	select {
	case sig := <-svc.tfEngine.Signals():
		if sig.Action != strategy.ActionExit {
			t.Fatalf("signal %+v", sig)
		}
	case <-time.After(time.Second):
		t.Fatal("the stop waited for Redis")
	}
}
