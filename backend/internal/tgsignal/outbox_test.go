package tgsignal

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

func TestOutboxRetriesInOrderAndGivesUp(t *testing.T) {
	var sent, notes []string
	alerts, down := 0, true
	o := newOutbox(func(_ context.Context, it outItem, _ bool) error {
		if down {
			return errors.New("redis down")
		}
		sent = append(sent, it.what)
		return nil
	}, func(it outItem, line string, alert bool) {
		notes = append(notes, line)
		if alert {
			alerts++
		}
	})
	ctx := context.Background()
	o.publish(ctx, outItem{what: "activate", expires: tNow.Add(time.Minute)})
	o.publish(ctx, outItem{what: "exit", closes: true, expires: tNow.Add(time.Hour)})
	if o.step(ctx, tNow) || alerts != 1 {
		t.Fatalf("sent while down, or exit delay not alerted (%d)", alerts)
	}
	down = false
	// Redis is back but items wait: a new message goes behind them.
	o.publish(ctx, outItem{what: "move_sl", expires: tNow.Add(time.Hour)})
	for o.waiting() {
		// The activate is too old by now; the exit still goes.
		if !o.step(ctx, tNow.Add(5*time.Minute)) {
			t.Fatal("not sent")
		}
	}
	if got := strings.Join(sent, ","); got != "exit,move_sl" {
		t.Fatalf("sent %q", got)
	}
	if !strings.Contains(strings.Join(notes, "|"), "PUBLISH_LOST: activate") || alerts != 2 {
		t.Fatalf("lost message not reported: %v, %d alerts", notes, alerts)
	}
}

func TestExpiresAt(t *testing.T) {
	recv := time.Date(2026, 12, 22, 10, 0, 0, 0, istZone)
	if got := expiresAt(recv, false); !got.Equal(recv.Add(2 * time.Minute)) {
		t.Fatalf("ordinary: %v", got)
	}
	if got := expiresAt(recv, true); !got.Equal(time.Date(2026, 12, 23, 0, 0, 0, 0, istZone)) {
		t.Fatalf("exit: %v", got)
	}
}

// An exit read while Redis is down reaches the stream, once, when it is back.
func TestExitSurvivesRedisOutage(t *testing.T) {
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

	h, _, _ := newTestHandler(t, nil)
	svc := &Service{h: h, rdb: redis.NewClient(&redis.Options{Addr: addr, MaxRetries: -1})}
	defer svc.rdb.Close()
	var wg sync.WaitGroup
	defer wg.Wait()
	svc.out = newOutbox(svc.sendItem, func(outItem, string, bool) {})
	svc.out.every = 20 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	f := model.TGFollowUp{ChatID: 42, MsgID: 2, ReplyToMsgID: 1, Action: model.TGExit, ReceivedAt: time.Now()}
	if err := svc.publishFollowUp(f); err != nil || !svc.out.waiting() {
		t.Fatalf("not queued: %v", err)
	}
	wg.Add(1)
	go func() { defer wg.Done(); svc.out.run(ctx) }()

	cmd := exec.Command(bin, "--port", port, "--bind", "127.0.0.1", "--save", "", "--appendonly", "no", "--dir", t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	for svc.out.waiting() {
		if !sleepCtx(ctx, 20*time.Millisecond) {
			t.Fatal("exit never sent")
		}
	}
	msgs, err := svc.rdb.XRange(ctx, model.TGFollowUpStream, "-", "+").Result()
	if err != nil || len(msgs) != 1 {
		t.Fatalf("stream %v %v", msgs, err)
	}
	payload := msgs[0].Values["p"].(string)
	var got model.TGFollowUp
	if json.Unmarshal([]byte(payload), &got) != nil || got.Action != model.TGExit || got.ReplyToMsgID != 1 {
		t.Fatalf("payload %s", payload)
	}
	// A send that timed out but did arrive is not written twice.
	it := outItem{channel: model.TGFollowUpChannel, stream: model.TGFollowUpStream, payload: []byte(payload), chat: 42, msgID: 2}
	if err := svc.sendItem(ctx, it, true); err != nil {
		t.Fatal(err)
	}
	if n := svc.rdb.XLen(ctx, model.TGFollowUpStream).Val(); n != 1 {
		t.Fatalf("resent: %d entries", n)
	}
	cancel()
}
