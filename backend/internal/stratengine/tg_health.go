package stratengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/heartbeat"
	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
)

// The caller's calls and exits reach us only through tgsignal. When it is
// down, or Telegram stops answering it, in market hours, the operator is
// told once, and once more when it is back.

const (
	tgHealthEvery = 10 * time.Second
	// tgDownAfter is how long it may be down before the alert (a deploy or
	// a reconnect is shorter).
	tgDownAfter = time.Minute
	// tgPollSilent: Telegram has not answered a channel poll for this long.
	tgPollSilent = time.Minute
)

// tgHealth decides when to alert.
type tgHealth struct {
	since time.Time // down since, zero = up
	told  bool
}

// step takes the state now (why = "" when healthy) and returns the alert to
// send, "" for none.
func (h *tgHealth) step(why string, open bool, now time.Time) string {
	switch {
	case !open:
		*h = tgHealth{}
	case why == "":
		told, since := h.told, h.since
		*h = tgHealth{}
		if told {
			return fmt.Sprintf("Telegram is read again (it was down for %s). Check open trades for an exit posted meanwhile", now.Sub(since).Round(time.Second))
		}
	case h.since.IsZero():
		h.since = now
	case !h.told && now.Sub(h.since) >= tgDownAfter:
		h.told = true
		return "Telegram calls and exits are NOT read: " + why + ". Watch open trades by hand"
	}
	return ""
}

// tgDownWhy is why Telegram is not read now, "" when it is.
func tgDownWhy(alive bool, raw string, now time.Time) string {
	if !alive {
		return "tgsignal is not running"
	}
	var st model.TGStatus
	if raw == "" || json.Unmarshal([]byte(raw), &st) != nil {
		return "" // starting: the heartbeat says it runs
	}
	switch t := st.Telegram; {
	case !t.Connected:
		if t.LastError != "" {
			return "no Telegram session (" + t.LastError + ")"
		}
		return "no Telegram session"
	case len(t.Chats) == 0 || now.Before(t.LastFloodAt.Add(time.Duration(t.LastFloodSec)*time.Second+tgPollSilent)):
		return "" // nothing to poll, or paused by a FLOOD_WAIT (push goes on)
	case !t.LastPollAt.IsZero() && now.Sub(t.LastPollAt) > tgPollSilent:
		return "Telegram has not answered since " + t.LastPollAt.In(markethours.IST).Format("15:04:05")
	}
	return ""
}

// tgHealthLoop watches tgsignal until ctx ends.
func (svc *Service) tgHealthLoop(ctx context.Context) {
	var h tgHealth
	for sleepCtx(ctx, tgHealthEvery) {
		now := svc.now()
		why, err := svc.tgHealthNow(ctx, now)
		if err != nil {
			continue // Redis is away: nothing known about tgsignal
		}
		if msg := h.step(why, markethours.IsMarketOpen(now), now); msg != "" {
			svc.operatorAlert(msg)
		}
	}
}

func (svc *Service) tgHealthNow(ctx context.Context, now time.Time) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	client := svc.redisWriter.Client()
	alive := true
	if err := client.Get(ctx, heartbeat.KeyPrefix+heartbeat.TGSignal).Err(); errors.Is(err, goredis.Nil) {
		alive = false
	} else if err != nil {
		return "", err
	}
	raw, err := client.Get(ctx, model.TGStatusKey).Result()
	if err != nil && !errors.Is(err, goredis.Nil) {
		return "", err
	}
	return tgDownWhy(alive, raw, now), nil
}
