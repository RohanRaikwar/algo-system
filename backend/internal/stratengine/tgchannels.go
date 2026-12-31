package stratengine

import (
	"context"
	"encoding/json"
	"log"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// wireTGStrategy connects a Telegram strategy's callbacks and registers it
// with the engine (safe while the engine runs).
func (svc *Service) wireTGStrategy(s *strategy.TelegramSignal) {
	s.SetOnEvent(func(callKey, event, detail string) { svc.publishTGOutcomeAsync(s.Name(), callKey, event, detail) })
	s.SetOnDrop(func(a strategy.TGArm, reason string) { svc.onTGDrop(s.Name(), a, reason) })
	if svc.tfEngine != nil {
		svc.tfEngine.Register(s)
	}
	log.Printf("[stratengine] 🟢 registered %s (Telegram calls on %s, wait for Active %v, ladder trail %d%%, trail %v step %d paise, fixed target %d%%)",
		s.Name(), model.TGSignalChannel, s.WaitsActive(), svc.cfg.TGLadderTrailPct, s.Trails(), svc.cfg.TGTrailStepPaise, svc.cfg.TGTargetPct)
}

// tgIsPaused reports whether chat is paused on the dashboard.
func (svc *Service) tgIsPaused(chat int64) bool {
	svc.tgMu.RLock()
	defer svc.tgMu.RUnlock()
	return svc.tgPaused[chat]
}

// tgAllowsBTST reports whether chat's next-day / BTST calls are traded
// (dashboard opt-in, default off).
func (svc *Service) tgAllowsBTST(chat int64) bool {
	svc.tgMu.RLock()
	defer svc.tgMu.RUnlock()
	return svc.tgBTST[chat]
}

// applyTGChannels makes the routing follow the dashboard's channel list:
// a strategy per channel (created and registered when new), its wait-for-
// Active setting, and paused chats. A channel removed from the list keeps
// its strategy registered, so an open trade keeps its stop. New strategies
// get their saved trade back when restore is set.
func (svc *Service) applyTGChannels(ctx context.Context, list []model.TGChannel, restore bool) {
	svc.tgMu.Lock()
	var created []*strategy.TelegramSignal
	chats := make(map[int64]*strategy.TelegramSignal, len(list))
	paused := make(map[int64]bool)
	btst := make(map[int64]bool)
	var live []string
	for _, c := range list {
		// Every call needs the caller's confirmation with CONFIRM_ALL,
		// except on a channel the dashboard marks buy-on-price.
		c.WaitActive = !c.BuyOnPrice && (svc.cfg.TGConfirmAll || c.WaitActive)
		// The trail needs STRAT_TG_TRAIL and the channel not switching it off.
		trail := svc.cfg.TGTrail && !c.NoTrail
		s := svc.tgByNameLocked(c.Strategy)
		if s == nil {
			sc := svc.tgStrategyConfig(svc.cfg)
			sc.WaitActive = c.WaitActive
			sc.ChannelCapPaise = c.EntryCapPaise
			sc.Trail = trail
			sc.NeedSL, sc.NeedTarget = c.NeedSL, c.NeedTarget
			s = strategy.NewTelegramSignal(c.Strategy, svc.cfg.Qty, sc)
			svc.tgStrategies = append(svc.tgStrategies, s)
			svc.wireTGStrategy(s)
			created = append(created, s)
		} else {
			if s.WaitsActive() != c.WaitActive {
				s.SetWaitActive(c.WaitActive)
				log.Printf("[stratengine] Telegram %s: wait for Active → %v (buy on price %v)", s.Name(), c.WaitActive, c.BuyOnPrice)
			}
			if s.EntryCap() != c.EntryCapPaise {
				s.SetEntryCap(c.EntryCapPaise)
				log.Printf("[stratengine] Telegram %s: channel entry cap → %d paise (0 = index default)", s.Name(), c.EntryCapPaise)
			}
			if s.Trails() != trail {
				s.SetTrail(trail)
				log.Printf("[stratengine] Telegram %s: trail → %v", s.Name(), trail)
			}
			if sl, target := s.NeedLevels(); sl != c.NeedSL || target != c.NeedTarget {
				s.SetNeedLevels(c.NeedSL, c.NeedTarget)
				log.Printf("[stratengine] Telegram %s: caller must give stop %v, target %v", s.Name(), c.NeedSL, c.NeedTarget)
			}
		}
		chats[c.ChatID] = s
		if c.Paused {
			paused[c.ChatID] = true
		}
		if c.BTST {
			btst[c.ChatID] = true
		}
		if c.Live {
			live = append(live, c.Strategy)
		}
	}
	svc.tgChats, svc.tgPaused, svc.tgBTST = chats, paused, btst
	svc.tgMu.Unlock()
	svc.applyTGLive(live)
	log.Printf("[stratengine] 📡 Telegram channels: %d followed, %d paused, %d new strategies", len(list), len(paused), len(created))
	if restore {
		for _, s := range created {
			svc.restoreTGPositionOf(ctx, s)
		}
	}
}

// loadTGChannels applies the dashboard's channel list from Redis, if one
// was saved; without it the env list (STRAT_TG_CHANNELS) stays.
func (svc *Service) loadTGChannels(ctx context.Context) {
	if svc.redisWriter == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := svc.redisWriter.Client().Get(ctx, model.TGChannelsKey).Result()
	switch {
	case err == goredis.Nil:
		return
	case err != nil:
		log.Printf("[stratengine] ⚠️ Telegram channels: %v (env list kept)", err)
		return
	}
	list, err := parseTGChannelList(raw)
	if err != nil {
		log.Printf("[stratengine] ⚠️ Telegram channels: %v (env list kept)", err)
		return
	}
	svc.applyTGChannels(ctx, list, false)
}

// tgChannelsLoop applies dashboard channel edits as they are published.
func (svc *Service) tgChannelsLoop(ctx context.Context) {
	if svc.redisWriter == nil {
		return
	}
	svc.tgSubscribe(ctx, model.TGChannelsChannel, func(payload string) {
		list, err := parseTGChannelList(payload)
		if err != nil {
			log.Printf("[stratengine] ⚠️ Telegram channels update refused: %v", err)
			return
		}
		svc.applyTGChannels(ctx, list, true)
	})
}

func parseTGChannelList(raw string) ([]model.TGChannel, error) {
	var list []model.TGChannel
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, err
	}
	return model.ValidateTGChannels(list)
}

// applyTGLive sets which channel strategies place real orders, from the
// dashboard's Live switches. Real money still needs STRAT_LIVE_ORDERS and a
// healthy broker session (the executor's own gate); without live orders the
// switch changes nothing and says so.
func (svc *Service) applyTGLive(names []string) {
	if svc.orderExecutor == nil {
		return
	}
	added, removed := svc.orderExecutor.SetLiveChannels(names)
	for _, n := range added {
		if svc.liveOn() {
			log.Printf("[stratengine] 💰 Telegram %s: REAL orders ON (dashboard)", n)
			svc.operatorAlert("Telegram " + n + ": real orders switched ON from the dashboard")
		} else {
			log.Printf("[stratengine] Telegram %s: Live switch on, but real orders are not armed (dashboard Settings → Real orders): orders stay paper", n)
		}
	}
	for _, n := range removed {
		log.Printf("[stratengine] Telegram %s: real orders OFF (an open real trade still exits at the broker)", n)
		if svc.liveOn() {
			svc.operatorAlert("Telegram " + n + ": real orders switched OFF from the dashboard")
		}
	}
}
