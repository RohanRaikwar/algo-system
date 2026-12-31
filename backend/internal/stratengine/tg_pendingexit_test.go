package stratengine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/portfolio"
	"trading-systemv1/internal/strategy"
)

var pendNow = time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST)

// pendService is a stratengine with one Telegram strategy; the Redis of
// from, when given, is shared: a restart of the same service.
func pendService(t *testing.T, from *Service, now time.Time) *Service {
	t.Helper()
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.tfEngine = strategy.NewTFEngine(16)
	svc.pnlTracker = portfolio.NewPnLTracker()
	svc.portfolio = portfolio.New()
	svc.cfg.SnapshotKey = "test:snapshot"
	svc.liveOrders = make(map[string]*liveOrderRuntime)
	svc.clock = func() time.Time { return now }
	if from == nil {
		parkRedis(t, svc)
		return svc
	}
	svc.redisWriter = from.redisWriter
	raw, err := svc.redisWriter.Client().Get(context.Background(), svc.executorSnapshotKey()).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	var ex map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ex); err != nil {
		t.Fatal(err)
	}
	if err := svc.orderExecutor.Restore(ex["order_executor"]); err != nil {
		t.Fatal(err)
	}
	svc.restoreTGPosition(context.Background())
	return svc
}

// pendHeld is a service whose call 1:2 is bought and saved.
func pendHeld(t *testing.T) *Service {
	t.Helper()
	svc := pendService(t, nil, pendNow)
	pendBuy(t, svc, pendNow)
	return svc
}

func pendBuy(t *testing.T, svc *Service, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := svc.armTGSignal(ctx, tgCall(at), at); err != nil {
		t.Fatal(err)
	}
	tick := model.Tick{Exchange: "NFO", Token: "CE24500", Price: 12050, EventTS: at.Add(time.Minute)}
	svc.orderExecutor.UpdateLTP(tick)
	sig := svc.tgByName(strategy.TelegramSignalName).OnTick(tick)
	if sig == nil {
		t.Fatal("no entry")
	}
	svc.executeAndPersist(ctx, *sig)
	if err := svc.persistExecutor(ctx); err != nil {
		t.Fatal(err)
	}
	svc.saveTGPosition(ctx, strategy.TelegramSignalName)
	if _, ok := svc.orderExecutor.GetEntryOrder(strategy.TelegramSignalName, model.SideCall); !ok {
		t.Fatal("not held")
	}
}

func pendExit(action model.TGFollowUpAction) model.TGFollowUp {
	return model.TGFollowUp{ChatID: 1, MsgID: 3, ReplyToMsgID: 2, Action: action, Text: "exit", ReceivedAt: pendNow}
}

func queued(svc *Service) []strategy.Signal {
	var out []strategy.Signal
	for {
		select {
		case s := <-svc.tfEngine.Signals():
			out = append(out, s)
		default:
			return out
		}
	}
}

func pendingCount(t *testing.T, svc *Service) int64 {
	t.Helper()
	n, err := svc.redisWriter.Client().HLen(context.Background(), model.TGPendingExitsKey).Result()
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// stratengine stops after reading the caller's exit, at each step before
// the order ran: the next start sends the exit, once.
func TestPendingExitSurvivesCrash(t *testing.T) {
	ctx := context.Background()
	for _, step := range []string{"queued", "handled"} {
		t.Run(step, func(t *testing.T) {
			a := pendHeld(t)
			a.applyTGFollowUp(ctx, pendExit(model.TGExit), pendNow)
			if len(queued(a)) != 1 {
				t.Fatal("exit not sent")
			}
			if step == "handled" {
				a.saveTGPosition(ctx, strategy.TelegramSignalName) // an event's save meanwhile
			}

			b := pendService(t, a, pendNow.Add(10*time.Minute))
			sigs := queued(b)
			if len(sigs) != 1 || sigs[0].Action != strategy.ActionExit || sigs[0].FNOToken != "CE24500" {
				t.Fatalf("resent %+v, want the exit of 1:2", sigs)
			}
			b.executeAndPersist(ctx, sigs[0])
			if _, ok := b.orderExecutor.GetEntryOrder(strategy.TelegramSignalName, model.SideCall); ok {
				t.Fatal("still held")
			}
			if n := pendingCount(t, b); n != 0 {
				t.Fatalf("%d pending exits after the close", n)
			}
			if again := queued(pendService(t, b, pendNow.Add(11*time.Minute))); len(again) != 0 {
				t.Fatalf("sold again: %+v", again)
			}
		})
	}
}

// "Wait for price" sells the trade too, and the call then waits again.
func TestPendingWaitPriceSurvivesCrash(t *testing.T) {
	a := pendHeld(t)
	a.applyTGFollowUp(context.Background(), pendExit(model.TGWaitPrice), pendNow)
	if len(queued(a)) != 1 {
		t.Fatal("exit not sent")
	}
	b := pendService(t, a, pendNow.Add(5*time.Minute))
	if sigs := queued(b); len(sigs) != 1 || sigs[0].Action != strategy.ActionExit {
		t.Fatalf("resent %+v", sigs)
	}
}

// A pending exit belongs to one purchase: the same call bought again is
// not sold by it.
func TestPendingExitNotForALaterPurchase(t *testing.T) {
	ctx := context.Background()
	a := pendHeld(t)
	a.applyTGFollowUp(ctx, pendExit(model.TGExit), pendNow)
	stale := a.redisWriter.Client().HGetAll(ctx, model.TGPendingExitsKey).Val()
	if len(stale) != 1 {
		t.Fatalf("pending %v", stale)
	}
	a.executeAndPersist(ctx, queued(a)[0])
	pendBuy(t, a, pendNow.Add(3*time.Minute))
	for k, v := range stale { // its removal never reached Redis
		a.redisWriter.Client().HSet(ctx, model.TGPendingExitsKey, k, v)
	}
	b := pendService(t, a, pendNow.Add(5*time.Minute))
	if sigs := queued(b); len(sigs) != 0 {
		t.Fatalf("sold the later purchase: %+v", sigs)
	}
	if n := pendingCount(t, b); n != 0 {
		t.Fatalf("%d stale pending exits kept", n)
	}
}

// An exit from an earlier day is not sent.
func TestPendingExitOnlySameDay(t *testing.T) {
	a := pendHeld(t)
	a.applyTGFollowUp(context.Background(), pendExit(model.TGExit), pendNow)
	b := pendService(t, a, pendNow.Add(24*time.Hour))
	if sigs := queued(b); len(sigs) != 0 {
		t.Fatalf("sent %+v", sigs)
	}
}

// With Redis away the exit is still sent.
func TestPendingExitNeverBlocks(t *testing.T) {
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.tfEngine = strategy.NewTFEngine(16)
	svc.pnlTracker, svc.portfolio = portfolio.NewPnLTracker(), portfolio.New()
	stop := parkRedis(t, svc)
	pendBuy(t, svc, pendNow)
	stop()
	svc.applyTGFollowUp(context.Background(), pendExit(model.TGExit), pendNow)
	if len(queued(svc)) != 1 {
		t.Fatal("exit not sent")
	}
}

// An exit read while its BUY is still queued is cleared like any other.
func TestPendingExitBeforeItsBuyRan(t *testing.T) {
	ctx := context.Background()
	svc := pendService(t, nil, pendNow)
	if _, err := svc.armTGSignal(ctx, tgCall(pendNow), pendNow); err != nil {
		t.Fatal(err)
	}
	tick := model.Tick{Exchange: "NFO", Token: "CE24500", Price: 12050, EventTS: pendNow.Add(time.Minute)}
	svc.orderExecutor.UpdateLTP(tick)
	buy := svc.tgByName(strategy.TelegramSignalName).OnTick(tick)
	svc.applyTGFollowUp(ctx, pendExit(model.TGExit), pendNow)
	if n := pendingCount(t, svc); n != 1 {
		t.Fatalf("%d pending exits, want 1", n)
	}
	svc.executeAndPersist(ctx, *buy)
	svc.executeAndPersist(ctx, queued(svc)[0])
	if n := pendingCount(t, svc); n != 0 || svc.tgExitOpenOf(strategy.TelegramSignalName) {
		t.Fatalf("%d pending exits left", n)
	}
}

// "Book small profit" sold the trade while it was in profit; a restart
// before the order ran sends that sale again, whatever the price is then.
func TestPendingSafeBookSurvivesCrash(t *testing.T) {
	ctx := context.Background()
	a := pendHeld(t)
	a.tgByName(strategy.TelegramSignalName).OnTick(model.Tick{Exchange: "NFO", Token: "CE24500", Price: 12500, EventTS: pendNow.Add(2 * time.Minute)})
	// The saved trade still has the buy price as its last price.
	a.applyTGFollowUp(ctx, pendExit("safe_book"), pendNow)
	if got := queued(a); len(got) != 1 || got[0].Action != strategy.ActionExit {
		t.Fatalf("no exit: %+v", got)
	}
	b := pendService(t, a, pendNow.Add(5*time.Minute))
	if got := queued(b); len(got) != 1 || got[0].Action != strategy.ActionExit {
		t.Fatalf("exit not sent again: %+v", got)
	}
}
