package stratengine

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"slices"
	"time"

	"trading-systemv1/internal/instruments"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/underlying"
)

// Lots per trade and index, set on the dashboard (Settings → Lots per
// trade), for paper and real alike. The lot size itself is the instrument
// master's; nobody sets it.

// lotsPerTrade is every index's lots per trade; 1 until the dashboard sets
// another number.
func (svc *Service) lotsPerTrade() map[string]int64 {
	out := map[string]int64{}
	for _, k := range underlying.Keys() {
		out[k] = 1
	}
	if set := svc.lots.Load(); set != nil {
		maps.Copy(out, *set)
	}
	return out
}

// applyLots takes the dashboard's lots for new trades of every channel. An
// open trade keeps its size: its exit sells what is held. nil (a config
// saved before this setting) and an invalid value change nothing.
func (svc *Service) applyLots(lots map[string]int64) {
	if lots == nil {
		return
	}
	if err := model.CheckLots(lots, underlying.Known, nil); err != nil {
		log.Printf("[stratengine] ⚠️  lots per trade not changed: %v", err)
		return
	}
	before := svc.lotsPerTrade()
	set := maps.Clone(lots)
	svc.lots.Store(&set) // before tgAll: a channel created meanwhile reads it
	now := svc.lotsPerTrade()
	if svc.orderExecutor != nil {
		svc.orderExecutor.SetLots(now)
	}
	for _, s := range svc.tgAll() {
		s.SetLots(now)
	}
	if !maps.Equal(before, now) {
		log.Printf("[stratengine] lots per trade (paper and real) → %v", now)
	}
}

// lotsOf is the lots of a stored trading config, nil when it has none.
func lotsOf(data []byte) map[string]int64 {
	var cfg struct {
		Lots map[string]int64 `json:"lots"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return nil
	}
	return cfg.Lots
}

// loadLots applies the saved lots before the first call can trade; the rest
// of the config follows in configUpdateLoop.
func (svc *Service) loadLots(ctx context.Context) {
	if svc.redisWriter == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if data, err := svc.redisWriter.Client().Get(cctx, tradingConfigKey).Bytes(); err == nil {
		svc.applyLots(lotsOf(data))
	}
}

// lotsMaster is the part of the instrument master the lots view reads.
type lotsMaster interface {
	OptionExpiriesOn(name, exchSeg string, from time.Time) []time.Time
	LotSizeOn(name, exchSeg string, expiry time.Time) int64
}

// lotSettings is the lots per trade of every configured index with the lot
// size of its nearest expiry, for the dashboard.
func (svc *Service) lotSettings(im lotsMaster, now time.Time) []model.LotSetting {
	lots := svc.lotsPerTrade()
	var out []model.LotSetting
	for _, p := range underlying.All() {
		s := model.LotSetting{Index: p.Key, Lots: lots[p.Key]}
		if exp, ok := nearestChainExpiry(im.OptionExpiriesOn(p.OptionName, p.FNOExchange, now), now); ok {
			s.Expiry = exp.Format("2006-01-02")
			if s.LotSize = im.LotSizeOn(p.OptionName, p.FNOExchange, exp); s.LotSize > 0 {
				s.MaxLots = int64(p.FreezeQty) / s.LotSize
			}
		}
		out = append(out, s)
	}
	return out
}

// lotView caches lotSettings' instrument-master part for a minute: it is
// asked for every 5 s and reads the whole master. One goroutine uses it.
type lotView struct {
	at   time.Time
	rows []model.LotSetting
}

func (v *lotView) get(svc *Service, now time.Time) []model.LotSetting {
	if v.rows == nil || now.Sub(v.at) >= time.Minute {
		v.at, v.rows = now, svc.lotSettings(instruments.GetInstrumentMaster(), now)
	}
	out, lots := slices.Clone(v.rows), svc.lotsPerTrade()
	for i := range out {
		out[i].Lots = lots[out[i].Index]
	}
	return out
}
