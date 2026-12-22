package stratengine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/heartbeat"
	"trading-systemv1/internal/model"
)

// One alert after a minute down, one on recovery, none for a short gap or
// outside market hours.
func TestTGHealthAlertsOnce(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var h tgHealth
	var got []string
	run := func(from, to int, why string, open bool) {
		for s := from; s < to; s += 10 {
			if m := h.step(why, open, t0.Add(time.Duration(s)*time.Second)); m != "" {
				got = append(got, m)
			}
		}
	}
	run(0, 50, "down", true)
	run(50, 100, "", true) // back within a minute
	if len(got) != 0 {
		t.Fatalf("short gap: %q", got)
	}
	run(100, 400, "down", true)
	run(400, 500, "", true)
	if len(got) != 2 || !strings.Contains(got[0], "NOT read: down") || !strings.Contains(got[1], "read again") {
		t.Fatalf("alerts %q", got)
	}
	run(500, 900, "down", false)
	if len(got) != 2 {
		t.Fatalf("market closed: %q", got[2:])
	}
}

func TestTGHealthReadsRedis(t *testing.T) {
	svc := &Service{}
	parkRedis(t, svc)
	ctx, now := context.Background(), time.Now()
	c := svc.redisWriter.Client()
	check := func(want string) {
		t.Helper()
		why, err := svc.tgHealthNow(ctx, now)
		if err != nil || !strings.Contains(why, want) || (want == "") != (why == "") {
			t.Fatalf("why %q err %v, want %q", why, err, want)
		}
	}
	status := func(tg model.TGTelegramStatus) {
		b, _ := json.Marshal(model.TGStatus{Telegram: tg})
		c.Set(ctx, model.TGStatusKey, b, time.Minute)
	}
	check("not running")
	c.Set(ctx, heartbeat.KeyPrefix+heartbeat.TGSignal, "1", time.Minute)
	check("")
	status(model.TGTelegramStatus{LastError: "AUTH_KEY"})
	check("AUTH_KEY")
	old, chats := now.Add(-2*time.Minute), []int64{1}
	status(model.TGTelegramStatus{Connected: true, Chats: chats, LastPollAt: old})
	check("not answered")
	// Nothing followed, or polling paused by a FLOOD_WAIT (push goes on).
	status(model.TGTelegramStatus{Connected: true, LastPollAt: old})
	check("")
	status(model.TGTelegramStatus{Connected: true, Chats: chats, LastPollAt: old, LastFloodAt: old, LastFloodSec: 300})
	check("")
	status(model.TGTelegramStatus{Connected: true, LastPollAt: now})
	check("")
}
