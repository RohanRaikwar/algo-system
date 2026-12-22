package stratengine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// Calls and follow-ups are read from one stream (model.TGEventStream) by
// one reader, in the order tgsignal sent them. With two streams a cancel
// could be read before its call, be ignored, and the call then armed.
// STRAT_TG_EVENTS=off goes back to the two older streams, which tgsignal
// still writes; only one kind is ever read.

// startTGReaders starts the reader the configuration picks.
func (svc *Service) startTGReaders(ctx context.Context) {
	events := svc.cfg.TGEvents
	for wait := time.Second; ; wait = min(wait*2, 30*time.Second) {
		err := svc.seedTGReaders(ctx, events)
		if err == nil {
			break
		}
		log.Printf("[stratengine] ⚠️ telegram stream positions: %v — retry in %s", err, wait)
		if !sleepCtx(ctx, wait) {
			return
		}
	}
	if events {
		svc.tgEventLoop(ctx)
		return
	}
	log.Printf("[stratengine] telegram calls and follow-ups: the two older streams (STRAT_TG_EVENTS=off)")
	go svc.tgSignalLoop(ctx)
	svc.tgFollowUpLoop(ctx)
}

// seedTGReaders sets where the chosen reader starts: its own saved
// position, or the other reader's when that one is newer (the setting was
// switched), so nothing is applied twice or skipped. Entries of all three
// streams are written together, so their ids (server time) compare.
func (svc *Service) seedTGReaders(ctx context.Context, events bool) error {
	client := svc.redisWriter.Client()
	mine := []string{model.TGEventStreamLastKey}
	other := []string{model.TGSignalStreamLastKey, model.TGFollowUpStreamLastKey}
	if !events {
		mine, other = other, mine
	}
	get := func(key string) (string, error) {
		id, err := client.Get(ctx, key).Result()
		if err == goredis.Nil {
			return "", nil
		}
		return id, err
	}
	newest := ""
	for _, k := range other {
		id, err := get(k)
		if err != nil {
			return err
		}
		if streamIDLess(newest, id) {
			newest = id
		}
	}
	for _, k := range mine {
		id, err := get(k)
		if err != nil {
			return err
		}
		if !streamIDLess(id, newest) {
			continue
		}
		if err := client.Set(ctx, k, newest, 0).Err(); err != nil {
			return err
		}
		log.Printf("[stratengine] %s: starts at %s, where the other reader stopped", k, newest)
	}
	return nil
}

// streamIDLess orders Redis stream ids ("ms-seq"); "" is before any.
func streamIDLess(a, b string) bool {
	parse := func(id string) (ms, seq uint64) {
		x, y, _ := strings.Cut(id, "-")
		ms, _ = strconv.ParseUint(x, 10, 64)
		seq, _ = strconv.ParseUint(y, 10, 64)
		return ms, seq
	}
	if a == "" || b == "" {
		return a == "" && b != ""
	}
	am, as := parse(a)
	bm, bs := parse(b)
	return am < bm || (am == bm && as < bs)
}

// tgEventLoop applies calls and follow-ups in order.
func (svc *Service) tgEventLoop(ctx context.Context) {
	svc.tgStream(ctx, model.TGEventStream, model.TGEventStreamLastKey, func(payload string) {
		var e model.TGEvent
		err := json.Unmarshal([]byte(payload), &e)
		switch {
		case err != nil:
		case e.V != model.TGEventVersion:
			err = fmt.Errorf("version %d", e.V)
		case e.Type == model.TGEventCall:
			svc.onTGSignal(ctx, string(e.Data))
			return
		case e.Type == model.TGEventFollowUp:
			svc.onTGFollowUp(ctx, string(e.Data))
			return
		default:
			err = fmt.Errorf("type %q", e.Type)
		}
		log.Printf("[stratengine] 🚨 telegram event %q not readable: %v", e.Key, err)
		svc.operatorAlert(fmt.Sprintf("Telegram message %s could not be read by stratengine (%v): are tgsignal and stratengine the same version? Check this call by hand", e.Key, err))
	})
}
