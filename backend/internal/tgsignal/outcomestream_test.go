package tgsignal

import (
	"context"
	"encoding/json"
	"net"
	"os/exec"
	"testing"
	"time"

	"github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

func ownRedis(t *testing.T) *redis.Client {
	t.Helper()
	bin, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("no redis-server")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	_, port, _ := net.SplitHostPort(addr)
	cmd := exec.Command(bin, "--port", port, "--bind", "127.0.0.1", "--save", "", "--appendonly", "no", "--dir", t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	c := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { c.Close() })
	for i := 0; c.Ping(context.Background()).Err() != nil; i++ {
		if i > 200 {
			t.Fatal("redis-server did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return c
}

// ARMED is published while tgsignal is stopped: the next start reads it
// before it reopens the calls, so the caller's next posts still link.
func TestOutcomesOfDowntimeReopenTheCall(t *testing.T) {
	ctx := context.Background()
	h, _, j := newTestHandler(t, nil)
	svc := &Service{h: h, rdb: ownRedis(t), journal: j}
	put := func(o model.TGOutcome) {
		b, _ := json.Marshal(o)
		if err := svc.rdb.XAdd(ctx, &redis.XAddArgs{Stream: model.TGOutcomeStream, Values: map[string]any{"p": b}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if now.In(istZone).Format("15:04") < "00:05" {
		t.Skip("day boundary")
	}
	put(model.TGOutcome{CallKey: "42:9", Event: "EXIT", TS: now}) // applied before the stop
	id := svc.rdb.XRevRangeN(ctx, model.TGOutcomeStream, "+", "-", 1).Val()[0].ID
	svc.rdb.Set(ctx, model.TGOutcomeStreamLastKey, id, 0)
	if err := j.Record(Entry{ReceivedAt: now, SentAt: now, ChatID: 42, MsgID: 7, Verdict: VerdictSent,
		Text: "NIFTY 24500 CE BUY ABOVE 120 SL 100 TGT 140"}); err != nil {
		t.Fatal(err)
	}
	until := now.Add(47 * time.Minute)
	put(model.TGOutcome{CallKey: "42:7", Event: TGEventArmed, Detail: "armed", TS: now, ArmUntil: until})

	svc.catchUpOutcomes(ctx)
	if n, err := h.ctxs.load(j, []int64{42}, Defaults{}, time.Now()); err != nil || n != 1 {
		t.Fatalf("reopened %d calls (%v), want 1", n, err)
	}
	if last := svc.rdb.Get(ctx, model.TGOutcomeStreamLastKey).Val(); last == id {
		t.Fatal("position not saved: the outcome would be applied again")
	}
	svc.catchUpOutcomes(ctx)
	if ev := outcomeEvents(svc.rdb.HGet(ctx, model.TGOutcomesKey, "42:7").Val()); len(ev) != 1 {
		t.Fatalf("applied %v, want ARMED once", ev)
	}
}

// The typed arm window wins; the detail text is only the fallback for a
// stratengine that does not send it yet.
func TestArmWindowFromTypedField(t *testing.T) {
	cs := newContexts()
	c := model.TGSignal{ChatID: 42, MsgID: 7}
	tc := &tradeCtx{call: c, msgIDs: map[int]bool{7: true}}
	cs.byChat[42] = append(cs.byChat[42], tc)
	at := time.Now()
	cs.applyOutcome(model.TGOutcome{CallKey: "42:7", Event: TGEventArmed, Detail: "x", ArmUntil: at.Add(time.Hour)}, at)
	if !tc.armUntil.Equal(at.Add(time.Hour)) {
		t.Fatalf("arm until %v", tc.armUntil)
	}
	cs.applyOutcome(model.TGOutcome{CallKey: "42:7", Event: TGEventArmed, Detail: "x, waits 90m"}, at)
	if !tc.armUntil.Equal(at.Add(90 * time.Minute)) {
		t.Fatalf("fallback arm until %v", tc.armUntil)
	}
}
