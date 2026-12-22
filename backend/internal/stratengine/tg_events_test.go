package stratengine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

func addEvent(t *testing.T, svc *Service, typ, key string, v any) {
	t.Helper()
	data, _ := json.Marshal(v)
	p, _ := json.Marshal(model.TGEvent{V: model.TGEventVersion, Type: typ, Key: key, Data: data})
	if err := svc.redisWriter.Client().XAdd(context.Background(), &goredis.XAddArgs{Stream: model.TGEventStream, Values: map[string]any{"p": p}}).Err(); err != nil {
		t.Fatal(err)
	}
}

// A call and its cancel wait for stratengine: the cancel is read after its
// call, so nothing is left waiting to buy.
func TestQueuedCallAndCancelNeverArm(t *testing.T) {
	svc := pendService(t, nil, pendNow)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.redisWriter.Client().Set(ctx, model.TGEventStreamLastKey, "0-0", 0)
	call := tgCall(pendNow)
	addEvent(t, svc, model.TGEventCall, call.Key(), call)
	addEvent(t, svc, model.TGEventFollowUp, "1:3", pendExit(model.TGCancel))
	done := make(chan struct{})
	go func() { svc.tgEventLoop(ctx); close(done) }()
	waitFor(t, func() bool {
		return svc.redisWriter.Client().Get(ctx, model.TGEventStreamLastKey).Val() == svc.redisWriter.Client().XRevRangeN(ctx, model.TGEventStream, "+", "-", 1).Val()[0].ID
	})
	cancel()
	<-done
	if arms := svc.tgByName(strategy.TelegramSignalName).Arms(); len(arms) != 0 {
		t.Fatalf("still waiting: %+v", arms)
	}
	if _, ok := svc.tgContracts.get(call.Key()); !ok {
		t.Fatal("the call was never armed: the test proves nothing")
	}
}

// Switching readers starts where the other one stopped: nothing is applied
// twice, nothing between is lost.
func TestEventReaderStartsWhereTheOldOnesStopped(t *testing.T) {
	svc := pendService(t, nil, pendNow)
	ctx := context.Background()
	c := svc.redisWriter.Client()
	c.Set(ctx, model.TGSignalStreamLastKey, "1000-0", 0)
	c.Set(ctx, model.TGFollowUpStreamLastKey, "2000-1", 0)
	if err := svc.seedTGReaders(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got := c.Get(ctx, model.TGEventStreamLastKey).Val(); got != "2000-1" {
		t.Fatalf("events start %q", got)
	}
	c.Set(ctx, model.TGEventStreamLastKey, "9000-0", 0)
	if err := svc.seedTGReaders(ctx, true); err != nil { // an ordinary restart
		t.Fatal(err)
	}
	if got := c.Get(ctx, model.TGEventStreamLastKey).Val(); got != "9000-0" {
		t.Fatalf("restart moved the reader to %q", got)
	}
	if err := svc.seedTGReaders(ctx, false); err != nil { // switched back
		t.Fatal(err)
	}
	for _, k := range []string{model.TGSignalStreamLastKey, model.TGFollowUpStreamLastKey} {
		if got := c.Get(ctx, k).Val(); got != "9000-0" {
			t.Fatalf("%s %q", k, got)
		}
	}
}

// A late exit sells only a trade entered before the caller posted it, and
// only within its limit.
func TestLateExitChecksTheTrade(t *testing.T) {
	entered := pendNow.Add(time.Minute) // pendBuy
	for _, c := range []struct {
		name  string
		sent  time.Time
		until time.Time
		now   time.Time
		sold  bool
	}{
		{"after the entry", entered.Add(time.Minute), entered.Add(6 * time.Minute), entered.Add(4 * time.Minute), true},
		{"before the entry", entered.Add(-10 * time.Second), entered.Add(5 * time.Minute), entered.Add(time.Minute), false},
		{"past the limit", entered.Add(time.Minute), entered.Add(6 * time.Minute), entered.Add(7 * time.Minute), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := pendHeld(t)
			n := &captureNotifier{}
			svc.notifier = n
			f := pendExit(model.TGExit)
			f.SentAt, f.ReceivedAt, f.LateUntil = c.sent, c.now, c.until
			svc.applyTGFollowUp(context.Background(), f, c.now)
			if sold := len(queued(svc)) == 1; sold != c.sold {
				t.Fatalf("sold %v, want %v", sold, c.sold)
			}
			if !c.sold {
				waitFor(t, func() bool { return n.count() == 1 })
			}
		})
	}
}

// A late exit never touches a call that is still waiting.
func TestLateExitLeavesWaitingCall(t *testing.T) {
	svc := pendService(t, nil, pendNow)
	if _, err := svc.armTGSignal(context.Background(), tgCall(pendNow), pendNow); err != nil {
		t.Fatal(err)
	}
	f := pendExit(model.TGExit)
	f.SentAt, f.LateUntil = pendNow.Add(time.Minute), pendNow.Add(5*time.Minute)
	svc.applyTGFollowUp(context.Background(), f, pendNow.Add(2*time.Minute))
	if arms := svc.tgByName(strategy.TelegramSignalName).Arms(); len(arms) != 1 {
		t.Fatalf("arms %+v", arms)
	}
}
