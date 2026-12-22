// TELEGRAM_SIGNAL: option calls read from a Telegram group by the tgsignal
// service arrive on cmd:tgsignal. Each call's contract is resolved from the
// instrument master, streamed, and armed in the strategy, which buys when
// the premium reaches the call's trigger (see strategy.TelegramSignal).

package stratengine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strconv"
	"sync"
	"time"

	"trading-systemv1/internal/instruments"
	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/orderexec"
	"trading-systemv1/internal/strategy"
	"trading-systemv1/internal/underlying"

	goredis "github.com/go-redis/redis/v8"
)

// tgSignalMaxAge drops calls that sat on the bus (stratengine down or
// slow); the tgsignal service already drops old Telegram messages.
const tgSignalMaxAge = 2 * time.Minute

// tgSignalLoop arms each call.
func (svc *Service) tgSignalLoop(ctx context.Context) {
	svc.tgStream(ctx, model.TGSignalStream, model.TGSignalStreamLastKey, func(payload string) {
		var call model.TGSignal
		if err := json.Unmarshal([]byte(payload), &call); err != nil {
			log.Printf("[stratengine] tgsignal bad payload: %v", err)
			return
		}
		now := time.Now()
		svc.observeTGStages(call.SentAt, call.ReceivedAt, call.PublishedAt, now, call.RecvLagMS)
		svc.tgRecv.put(call.Key(), call.ReceivedAt, now)
		if !call.ReceivedAt.IsZero() {
			log.Printf("[stratengine] ⏱ telegram call %s: sent→recv %s, read %dms, published→here %dms",
				call.Key(), recvLagText(call.SentAt, call.ReceivedAt, call.RecvLagMS), call.ReadMS, now.Sub(call.PublishedAt).Milliseconds())
		}
		tg := svc.tgForChat(call.ChatID)
		res, err := svc.armTGSignal(ctx, call, now)
		if err == nil && res == strategy.TGParked {
			log.Printf("[stratengine] 🌙 telegram call %s parked for the next session (BTST/for tomorrow)", call.Key())
			svc.publishTGOutcome(ctx, call.Key(), "PARKED", "BTST / for tomorrow — will arm at the next session open")
			return
		}
		if err != nil && res == strategy.TGEditIgnored {
			// An edit of a call we hold: the trade goes on, so this is
			// not a refusal (that would close the call's context).
			log.Printf("[stratengine] ✏️ telegram call %s edit ignored: %v", call.Key(), err)
			svc.publishTGOutcome(ctx, call.Key(), strategy.TGEditIgnored, err.Error())
			svc.operatorAlert(fmt.Sprintf("Telegram %s: %v", call.Key(), err))
			return
		}
		if err != nil {
			log.Printf("[stratengine] 📵 telegram call %s refused: %v", call.Key(), err)
			svc.publishTGOutcome(ctx, call.Key(), "REFUSED", err.Error())
			token, exch := svc.tgIndexOf(call.Underlying)
			svc.recordRefusedEntry(ctx, strategy.Signal{
				StrategyName: tg.Name(),
				Side:         call.Side(),
				Token:        token,
				Exchange:     exch,
				Strike:       call.Strike,
				Reason:       call.Text,
			}, "telegram call: "+err.Error(), now)
			return
		}
		if res == strategy.TGSLRaised {
			svc.saveTGPosition(ctx, tg.Name())
		} else {
			svc.saveTGArms(ctx, tg.Name())
		}
	})
}

// tgFollowUpLoop applies the caller's replies (exit, SL hit, SL cost).
func (svc *Service) tgFollowUpLoop(ctx context.Context) {
	svc.tgStream(ctx, model.TGFollowUpStream, model.TGFollowUpStreamLastKey, func(payload string) {
		var f model.TGFollowUp
		if err := json.Unmarshal([]byte(payload), &f); err != nil {
			log.Printf("[stratengine] tgfollowup bad payload: %v", err)
			return
		}
		now := time.Now()
		svc.observeTGStages(f.SentAt, f.ReceivedAt, f.PublishedAt, now, f.RecvLagMS)
		if !f.PublishedAt.IsZero() {
			log.Printf("[stratengine] ⏱ telegram follow-up %s %s: sent→recv %s, recv→publish %.1fms, publish→here %.1fms",
				f.Key(), f.Action, recvLagText(f.SentAt, f.ReceivedAt, f.RecvLagMS),
				float64(f.PublishedAt.Sub(f.ReceivedAt).Microseconds())/1000, float64(now.Sub(f.PublishedAt).Microseconds())/1000)
		}
		sig, res, err := svc.tgFollowUp(f, now)
		key := f.CallKey()
		if key == "" {
			key = f.Key()
		}
		if err != nil {
			log.Printf("[stratengine] ↩️ telegram follow-up %s ignored: %v", f.Key(), err)
			svc.publishTGOutcome(ctx, key, "FOLLOW_UP_IGNORED", fmt.Sprintf("%s (%s): %v", f.Action, f.Key(), err))
			return
		}
		log.Printf("[stratengine] ↩️ telegram follow-up %s → %s %s", f.Key(), f.Action, res)
		if sig != nil {
			svc.tfEngine.SendSignal(*sig)
			return // handleSignal saves the position
		}
		svc.saveTGPosition(ctx, svc.tgForChat(f.ChatID).Name())
	})
}

// observeTGStages records the Telegram stages of a call or follow-up:
// Telegram send → tgsignal, tgsignal receive → publish, and publish →
// stratengine. Zero stamps are skipped. Send → receive uses recvLagMS
// (clock-corrected by tgsignal) when set, at the middle of its 1 s range.
func (svc *Service) observeTGStages(sent, recv, published, now time.Time, recvLagMS int64) {
	switch {
	case recvLagMS > 0:
		lo, hi := model.TGRecvLagRange(recvLagMS)
		svc.orderExecutor.ObserveStage("tg_sent_to_recv", time.Duration((lo+hi)/2)*time.Millisecond)
	case !sent.IsZero() && !recv.IsZero():
		svc.orderExecutor.ObserveStage("tg_sent_to_recv", recv.Sub(sent))
	}
	if !recv.IsZero() && !published.IsZero() {
		svc.orderExecutor.ObserveStage("tg_recv_to_publish", published.Sub(recv))
	}
	if !published.IsZero() {
		svc.orderExecutor.ObserveStage("tg_publish_to_engine", now.Sub(published))
	}
}

// tgFollowUp checks a follow-up's age and hands it to the strategy. An
// exit is never too old within its day (exits are never blocked: one
// read back from the stream after a restart still closes the trade);
// other follow-ups older than tgSignalMaxAge are refused.
func (svc *Service) tgFollowUp(f model.TGFollowUp, now time.Time) (*strategy.Signal, string, error) {
	if !f.ReceivedAt.IsZero() && now.Sub(f.ReceivedAt) > tgSignalMaxAge && !(isTGExit(f.Action) && sameISTDay(f.ReceivedAt, now)) {
		return nil, "", fmt.Errorf("stale follow-up from %s", f.ReceivedAt.Format(time.RFC3339))
	}
	return svc.tgForChat(f.ChatID).FollowUp(f)
}

// isTGExit: the follow-up closes the trade.
func isTGExit(a model.TGFollowUpAction) bool {
	return a == model.TGExit || a == model.TGSLHit || a == model.TGTargetHit
}

var istZone = time.FixedZone("IST", 5*3600+1800)

func sameISTDay(a, b time.Time) bool {
	return a.In(istZone).Format("2006-01-02") == b.In(istZone).Format("2006-01-02")
}

// tgStreamBlock is how long one XREAD waits for a new entry; a new entry
// returns it at once.
const tgStreamBlock = 5 * time.Second

// tgStream runs handle for each entry of stream, in order, from the last
// id applied (saved in lastKey after each one), so entries written while
// stratengine was down or reconnecting are read when it is back. An entry handled
// but not yet saved when the process stopped is read again: calls and
// follow-ups are safe to apply twice (a repeated call is the same
// message, Arm; a closed trade ignores a second exit). The first run,
// with no saved id, starts after the stream's newest entry.
func (svc *Service) tgStream(ctx context.Context, stream, lastKey string, handle func(string)) {
	readTGStream(ctx, svc.redisWriter.Client(), stream, lastKey, handle)
}

func readTGStream(ctx context.Context, client *goredis.Client, stream, lastKey string, handle func(string)) {
	// A concrete start id, never "$": "$" means "after the newest entry
	// at this call", so an entry written between two reads would be
	// skipped. Without a saved id, start after the newest entry now.
	last := ""
	backoff := time.Second
	for ctx.Err() == nil {
		id, err := client.Get(ctx, lastKey).Result()
		if err == nil || err == goredis.Nil {
			last = id
			if last == "" {
				newest, xerr := client.XRevRangeN(ctx, stream, "+", "-", 1).Result()
				if xerr != nil {
					err = xerr
				} else {
					last = "0-0"
					if len(newest) == 1 {
						last = newest[0].ID
					}
					log.Printf("[stratengine] %s: no saved position, reading entries after %s", stream, last)
					break
				}
			} else {
				log.Printf("[stratengine] %s: reading from %s", stream, last)
				break
			}
		}
		log.Printf("[stratengine] ⚠️  %s: last id: %v — retry in %s", stream, err, backoff)
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 30*time.Second)
	}
	backoff = time.Second
	for ctx.Err() == nil {
		res, err := client.XRead(ctx, &goredis.XReadArgs{Streams: []string{stream, last}, Count: 100, Block: tgStreamBlock}).Result()
		if err == goredis.Nil {
			continue // nothing new within the block
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("[stratengine] ⚠️  %s read: %v — retry in %s", stream, err, backoff)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		for _, st := range res {
			for _, m := range st.Messages {
				if p, ok := m.Values["p"].(string); ok {
					handle(p)
				}
				last = m.ID
				// Not on ctx: a shutdown right after handle must still
				// save, or the restart would skip what came after.
				sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				if err := client.Set(sctx, lastKey, last, 0).Err(); err != nil {
					log.Printf("[stratengine] ⚠️  %s: save last id %s: %v", stream, last, err)
				}
				cancel()
			}
		}
	}
}

// tgSubBuffer is the subscription buffer for Telegram pub/sub channels.
const tgSubBuffer = 1000

// tgSubscribe runs handle for each message on channel, resubscribing if
// the subscription drops.
func (svc *Service) tgSubscribe(ctx context.Context, channel string, handle func(string)) {
	client := svc.redisWriter.Client()
	backoff := time.Second
	for ctx.Err() == nil {
		sub := client.Subscribe(ctx, channel)
		// A deeper buffer than go-redis's 100: a burst must not block
		// the reader (it drops after 1 min).
		for msg := range sub.Channel(goredis.WithChannelSize(tgSubBuffer)) {
			backoff = time.Second
			handle(msg.Payload)
		}
		_ = sub.Close()
		if ctx.Err() != nil {
			return
		}
		log.Printf("[stratengine] ⚠️  %s subscription closed — resubscribing in %s", channel, backoff)
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// armTGSignal resolves a call's contract, checks it against the market,
// streams it and arms it.
func (svc *Service) armTGSignal(ctx context.Context, call model.TGSignal, now time.Time) (string, error) {
	if err := call.Validate(); err != nil {
		return "", err
	}
	if svc.tgIsPaused(call.ChatID) {
		return "", fmt.Errorf("channel %d is paused on the dashboard", call.ChatID)
	}
	// BTST / "for tomorrow": trade it only if the channel opted in on the
	// dashboard (default off). When on, park it and arm at the next
	// session's open (nextDayArmLoop) instead of trading it today.
	if call.ForNextDay {
		if !svc.tgAllowsBTST(call.ChatID) {
			return "", fmt.Errorf("next-day/BTST call: channel %d does not trade BTST (enable it on the dashboard)", call.ChatID)
		}
		if err := svc.parkNextDay(ctx, call); err != nil {
			return "", fmt.Errorf("park next-day call: %w", err)
		}
		return strategy.TGParked, nil
	}
	if !call.ReceivedAt.IsZero() && now.Sub(call.ReceivedAt) > tgSignalMaxAge {
		return "", fmt.Errorf("stale call from %s", call.ReceivedAt.Format(time.RFC3339))
	}
	if !markethours.IsMarketOpen(now) {
		return "", fmt.Errorf("market closed")
	}
	prof, info, err := svc.tgContract(call, now)
	if err != nil {
		return "", err
	}
	if err := svc.tgMarketCheck(call, prof, info); err != nil {
		return "", err
	}
	svc.tgContracts.put(call.Key(), tgContractRef{Exchange: prof.FNOExchange, Token: info.Token}, now)
	if svc.subscribeHook != nil {
		svc.subscribeHook([]string{info.Token})
	} else if svc.redisWriter != nil {
		svc.publishSubscriptionMode(ctx, prof.FNOExchType, svc.fnoSubscribeMode(), info.Token)
	}
	arm := strategy.TGArm{
		Call:          call,
		IndexToken:    prof.IndexToken,
		IndexExchange: prof.IndexExchange,
		FNOExchange:   prof.FNOExchange,
		FNOToken:      info.Token,
		FNOSymbol:     info.Symbol,
		Qty:           svc.tgQtyOf(prof),
		ArmedAt:       now,
	}
	tg := svc.tgForChat(call.ChatID)
	if sig := tg.ReplaceResting(arm); sig != nil {
		// The caller edited the call before our entry filled: cancel that
		// entry (exit of a resting order) and wait for a new Active.
		svc.tfEngine.SendSignal(*sig)
		log.Printf("[stratengine] ✏️ telegram call %s edited before fill: entry cancelled, %s waits for Active", call.Key(), info.Symbol)
		return strategy.TGReplaced, nil
	}
	res, err := tg.Arm(arm)
	if err != nil {
		return res, err
	}
	entry := strconv.FormatInt(call.TriggerPaise, 10)
	if call.EntryHighPaise > call.TriggerPaise {
		entry += " to " + strconv.FormatInt(call.EntryHighPaise, 10) // a range call
	}
	detail := fmt.Sprintf("%s above %s SL %d (%s), waits %dm", info.Symbol, entry, call.SLPaise, call.Source, svc.cfg.TGArmMin)
	if tg.WaitsActive() {
		detail += " for Active"
	}
	if res != strategy.TGSLRaised { // the strategy reports its own SL moves
		svc.publishTGOutcome(ctx, call.Key(), res, detail)
	}
	log.Printf("[stratengine] 📨 telegram call %s %s: %s", call.Key(), res, detail)
	return res, nil
}

// tgMarketCheck refuses a call that does not match the market: a strike
// far from spot, or an entry far from the live premium. Either means the
// call was misread or names another contract. Unknown prices pass here;
// the strategy checks the first premium tick.
func (svc *Service) tgMarketCheck(call model.TGSignal, prof underlying.Profile, info instruments.StrikeInfo) error {
	if svc.orderExecutor == nil {
		return nil
	}
	if spot := svc.orderExecutor.GetLTP(prof.IndexToken); spot > 0 && svc.cfg.TGMaxStrikeGapPct > 0 {
		strike := call.Strike * 100
		gap := strike - spot
		if gap < 0 {
			gap = -gap
		}
		if gap*100 > spot*svc.cfg.TGMaxStrikeGapPct {
			return fmt.Errorf("strike %d is more than %d%% from %s spot %d", call.Strike, svc.cfg.TGMaxStrikeGapPct, prof.Key, spot/100)
		}
	}
	if ltp := svc.orderExecutor.GetLTP(info.Token); ltp > 0 && svc.cfg.TGMaxPriceGapPct > 0 {
		gap := ltp - call.TriggerPaise
		if gap < 0 {
			gap = -gap
		}
		if gap*100 > call.TriggerPaise*svc.cfg.TGMaxPriceGapPct {
			return fmt.Errorf("entry %d is more than %d%% from live premium %d", call.TriggerPaise, svc.cfg.TGMaxPriceGapPct, ltp)
		}
	}
	return nil
}

// publishTGOutcome reports what was done with a call to tgsignal's review
// log.
func (svc *Service) publishTGOutcome(ctx context.Context, callKey, event, detail string) {
	svc.publishTGOutcomeAt(ctx, time.Now(), callKey, event, detail)
}

// publishTGOutcomeAt publishes an outcome that happened at at.
func (svc *Service) publishTGOutcomeAt(ctx context.Context, at time.Time, callKey, event, detail string) {
	if svc.redisWriter == nil {
		return
	}
	o := svc.tgOutcome(callKey, event, detail, at)
	if o.MS > 0 && (event == "ENTERED" || event == "FILLED") {
		log.Printf("[stratengine] ⏱ telegram call %s %s %dms after the message was received", callKey, event, o.MS)
	}
	b, err := json.Marshal(o)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := svc.redisWriter.Client().Publish(ctx, model.TGOutcomeChannel, b).Err(); err != nil {
		log.Printf("[stratengine] tg outcome publish: %v", err)
	}
}

// tgOutcome builds an outcome stamped with its time since the call's
// message was received, when known.
func (svc *Service) tgOutcome(callKey, event, detail string, now time.Time) model.TGOutcome {
	o := model.TGOutcome{CallKey: callKey, Event: event, Detail: detail, TS: now}
	if recv, ok := svc.tgRecv.get(callKey); ok {
		o.MS = now.Sub(recv).Milliseconds()
	}
	if c, ok := svc.tgContracts.get(callKey); ok {
		o.Exchange, o.Token = c.Exchange, c.Token
	}
	return o
}

// publishTGOutcomeAsync is the event callback of the Telegram strategy
// called name: it runs under the strategy lock, so it must not block.
func (svc *Service) publishTGOutcomeAsync(name, callKey, event, detail string) {
	// Stamped now: each event publishes on its own goroutine, so tgsignal
	// orders a call's events by this time (an EXIT then a re-ARMED).
	at := time.Now()
	go func() {
		ctx := context.Background()
		// Waiting calls (armed, Active, dropped, entered) must survive a
		// restart too.
		svc.saveTGArms(ctx, name)
		// A raised stop (ladder or follow-up) must survive a restart and
		// show on the dashboard.
		if event == strategy.TGSLRaised || event == strategy.TGTargetsSet || event == strategy.TGRebased || event == strategy.TGLateFill || event == strategy.TGTargetHoldEnd {
			svc.saveTGPosition(ctx, name)
			svc.publishLiveOrders(ctx)
		}
		switch event {
		case strategy.TGSLRaised, strategy.TGLevelsSet, strategy.TGLateFill, strategy.TGRebased, strategy.TGTargetsSet, strategy.TGTargetHoldEnd:
			svc.syncTGLevels(name)
		case "DROPPED", "REFUSED", "ENTRY_REFUSED", "EXIT":
			svc.releaseTGContractLater(callKey)
		}
		svc.publishTGOutcomeAt(ctx, at, callKey, event, detail)
	}()
}

// onTGDrop puts a call dropped before entry on the chart as a refused
// entry at its index. It runs on the tick path with the strategy locked,
// so the Redis write is in a goroutine.
func (svc *Service) onTGDrop(name string, a strategy.TGArm, reason string) {
	sig := strategy.Signal{
		StrategyName: name,
		Side:         a.Call.Side(),
		Token:        a.IndexToken,
		Exchange:     a.IndexExchange,
		Strike:       a.Call.Strike,
		Reason:       a.Call.Text,
	}
	now := time.Now()
	go svc.recordRefusedEntry(context.Background(), sig, "telegram call dropped: "+reason, now)
}

// buildTGStrategies makes TELEGRAM_SIGNAL plus one strategy per
// STRAT_TG_CHANNELS chat, and the chat routing. Each holds its own trade.
func (svc *Service) buildTGStrategies(cfg Config) []*strategy.TelegramSignal {
	scfg := svc.tgStrategyConfig(cfg)
	main := scfg
	main.WaitActive = cfg.TGConfirmAll || slices.Contains(cfg.TGWaitActive, strategy.TelegramSignalName)
	if cfg.TGConfirmAll {
		log.Printf("[stratengine] Telegram: every call waits for the caller's Active or price post (STRAT_TG_CONFIRM_ALL); entry cap %v paise, else %d", cfg.TGEntryCapByIndex, cfg.TGEntryCapPaise)
	}
	svc.tgMu.Lock()
	defer svc.tgMu.Unlock()
	svc.tgStrategies = []*strategy.TelegramSignal{strategy.NewTelegramSignal(strategy.TelegramSignalName, cfg.Qty, main)}
	svc.tgChats = make(map[int64]*strategy.TelegramSignal)
	byName := make(map[string]*strategy.TelegramSignal)
	for chat, name := range cfg.TGChannels {
		s := byName[name]
		if s == nil {
			c := scfg
			c.WaitActive = cfg.TGConfirmAll || slices.Contains(cfg.TGWaitActive, name)
			s = strategy.NewTelegramSignal(name, cfg.Qty, c)
			byName[name] = s
			svc.tgStrategies = append(svc.tgStrategies, s)
		}
		svc.tgChats[chat] = s
	}
	return slices.Clone(svc.tgStrategies)
}

// tgStrategyConfig is the Telegram strategy settings shared by every channel.
func (svc *Service) tgStrategyConfig(cfg Config) strategy.TelegramSignalConfig {
	return strategy.TelegramSignalConfig{
		TargetPct:         cfg.TGTargetPct,
		MaxChasePct:       cfg.TGMaxChasePct,
		EntryCapPaise:     cfg.TGEntryCapPaise,
		EntryCapByIndex:   cfg.TGEntryCapByIndex,
		MaxPriceGapPct:    cfg.TGMaxPriceGapPct,
		LadderTrailPct:    cfg.TGLadderTrailPct,
		Trail:             cfg.TGTrail,
		TrailStepPaise:    cfg.TGTrailStepPaise,
		BreakevenByIndex:  cfg.TGBreakevenByIndex,
		TrailLockPct:      cfg.TGTrailLockPct,
		ArmFor:            time.Duration(cfg.TGArmMin) * time.Minute,
		TurnWatch:         cfg.TGTurnWatch,
		TurnWindow:        cfg.TGTurnWindow,
		TurnLookback:      cfg.TGTurnLookback,
		CallTargets:       cfg.TGCallTargets,
		Lots:              max(cfg.TGLots, 0),
		T1ExitLots:        max(cfg.TGT1ExitLots, 0),
		ExitAllAtT1:       cfg.TGExitAllAtT1,
		TargetHold:        cfg.TGTargetHold,
		DefaultTargetLots: max(cfg.TGDefaultTargetLots, 0),
		LotsByIndex:       cfg.TGLotsByIndex,
	}
}

// tgAll is every Telegram strategy (a copy; channels added live append).
func (svc *Service) tgAll() []*strategy.TelegramSignal {
	svc.tgMu.RLock()
	defer svc.tgMu.RUnlock()
	return slices.Clone(svc.tgStrategies)
}

// tgQtyOf is a Telegram call's signal quantity: STRAT_QTY for NIFTY, lots
// × lot size for another underlying (SENSEX 20), as the executor sizes
// the paper trade.
func (svc *Service) tgQtyOf(p underlying.Profile) int64 {
	if p.Key == underlying.Primary().Key {
		return svc.cfg.Qty
	}
	return extraQty(svc.cfg.LiveLots, p)
}

// tgByName is the Telegram strategy called name, nil if none.
func (svc *Service) tgByName(name string) *strategy.TelegramSignal {
	svc.tgMu.RLock()
	defer svc.tgMu.RUnlock()
	return svc.tgByNameLocked(name)
}

// tgByNameLocked is tgByName for a caller holding tgMu.
func (svc *Service) tgByNameLocked(name string) *strategy.TelegramSignal {
	for _, s := range svc.tgStrategies {
		if s.Name() == name {
			return s
		}
	}
	return nil
}

// tgForChat is the strategy that trades chat's calls: its own channel
// strategy, else TELEGRAM_SIGNAL.
func (svc *Service) tgForChat(chat int64) *strategy.TelegramSignal {
	svc.tgMu.RLock()
	defer svc.tgMu.RUnlock()
	if s := svc.tgChats[chat]; s != nil {
		return s
	}
	return svc.tgByNameLocked(strategy.TelegramSignalName)
}

// tgIndexOf is the index token and exchange of a call's underlying, empty
// when the underlying is not configured.
func (svc *Service) tgIndexOf(key string) (token, exchange string) {
	if key == underlying.Primary().Key {
		p := underlying.Primary()
		return p.IndexToken, p.IndexExchange
	}
	if ex := svc.extraFor(key); ex != nil {
		return ex.prof.IndexToken, ex.prof.IndexExchange
	}
	return "", ""
}

// tgContract finds the call's contract offline: on expiry day today's
// contract (callers trade the expiring weekly), else the nearest listed.
func (svc *Service) tgContract(call model.TGSignal, now time.Time) (underlying.Profile, instruments.StrikeInfo, error) {
	ist := now.In(markethours.IST)
	today := time.Date(ist.Year(), ist.Month(), ist.Day(), 0, 0, 0, 0, markethours.IST)
	if call.Underlying == underlying.Primary().Key {
		prof := underlying.Primary()
		if info, ok := svc.lookupOffline(now, today, call.Strike, call.OptionType); ok {
			return prof, info, nil
		}
		info, err := svc.resolveEntryContract(now, time.Time{}, call.Strike, call.OptionType)
		return prof, info, err
	}
	if ex := svc.extraFor(call.Underlying); ex != nil {
		if info, ok := svc.extraOffline(ex, now, today, call.Strike, call.OptionType); ok {
			return ex.prof, info, nil
		}
		if info, ok := svc.extraOffline(ex, now, time.Time{}, call.Strike, call.OptionType); ok {
			return ex.prof, info, nil
		}
		return ex.prof, instruments.StrikeInfo{}, fmt.Errorf("%s %d%s not in instrument master", call.Underlying, call.Strike, call.OptionType)
	}
	return underlying.Profile{}, instruments.StrikeInfo{}, fmt.Errorf("%s not configured (INDEX_TOKEN)", call.Underlying)
}

// saveTGPosition stores the named Telegram strategy's open trade, or
// clears it. Called after every Telegram strategy signal, from several
// goroutines: the strategy's save lock is held from reading the position to
// the write, so an older save never lands on a newer one.
func (svc *Service) saveTGPosition(ctx context.Context, name string) {
	tg := svc.tgByName(name)
	if tg == nil || svc.redisWriter == nil {
		return
	}
	mu, _ := svc.tgPosSaveMu.LoadOrStore(name, new(sync.Mutex))
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client := svc.redisWriter.Client()
	key := model.TGPositionKeyFor(name)
	p := tg.Position()
	if p == nil {
		if err := client.Del(ctx, key).Err(); err != nil {
			log.Printf("[stratengine] tgsignal clear position: %v", err)
		}
		return
	}
	b, err := json.Marshal(p)
	if err == nil {
		err = client.Set(ctx, key, b, 24*time.Hour).Err()
	}
	if err != nil {
		log.Printf("[stratengine] tgsignal save position: %v", err)
	}
}

// saveTGArms stores the named Telegram strategy's calls still waiting to
// enter, or clears them, so a restart keeps a call waiting for Active.
func (svc *Service) saveTGArms(ctx context.Context, name string) {
	tg := svc.tgByName(name)
	if tg == nil || svc.redisWriter == nil {
		return
	}
	svc.tgArmsSaveMu.Lock()
	defer svc.tgArmsSaveMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	client := svc.redisWriter.Client()
	key := model.TGArmsKeyFor(name)
	arms := tg.Arms()
	var err error
	if len(arms) == 0 {
		err = client.Del(ctx, key).Err()
	} else {
		var b []byte
		if b, err = json.Marshal(arms); err == nil {
			err = client.Set(ctx, key, b, 12*time.Hour).Err()
		}
	}
	if err != nil {
		log.Printf("[stratengine] tgsignal save waiting calls of %s: %v", name, err)
	}
}

// restoreTGArmsOf reinstates the strategy's saved waiting calls (those
// still inside their arm window) and subscribes their contracts again.
func (svc *Service) restoreTGArmsOf(ctx context.Context, tg *strategy.TelegramSignal, now time.Time) {
	if svc.redisWriter == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	raw, err := svc.redisWriter.Client().Get(rctx, model.TGArmsKeyFor(tg.Name())).Result()
	cancel()
	if err != nil {
		return
	}
	var arms []strategy.TGArm
	if err := json.Unmarshal([]byte(raw), &arms); err != nil {
		log.Printf("[stratengine] tgsignal bad saved waiting calls: %v", err)
		return
	}
	svc.applyRestoredTGArms(ctx, tg, arms, now)
}

func (svc *Service) applyRestoredTGArms(ctx context.Context, tg *strategy.TelegramSignal, arms []strategy.TGArm, now time.Time) {
	kept := tg.RestoreArms(arms, now)
	for _, a := range kept {
		svc.tgContracts.put(a.Call.Key(), tgContractRef{Exchange: a.FNOExchange, Token: a.FNOToken}, now)
		if svc.subscribeHook != nil {
			svc.subscribeHook([]string{a.FNOToken})
		} else if svc.redisWriter != nil {
			svc.publishSubscriptionMode(ctx, tgExchType(a.FNOExchange), svc.fnoSubscribeMode(), a.FNOToken)
		}
		log.Printf("[stratengine] %s restored waiting call %s %s (armed %s, active=%v)",
			tg.Name(), a.Call.Key(), a.FNOSymbol, a.ArmedAt.Format("15:04:05"), a.Active)
	}
	if len(kept) != len(arms) {
		svc.saveTGArms(ctx, tg.Name())
	}
}

// restoreTGPosition reinstates each Telegram strategy's saved trade when
// the executor still holds it, so its stop keeps working after a restart.
func (svc *Service) restoreTGPosition(ctx context.Context) {
	for _, tg := range svc.tgAll() {
		svc.restoreTGPositionOf(ctx, tg)
	}
}

func (svc *Service) restoreTGPositionOf(ctx context.Context, tg *strategy.TelegramSignal) {
	if svc.redisWriter == nil {
		return
	}
	name := tg.Name()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := svc.redisWriter.Client().Get(ctx, model.TGPositionKeyFor(name)).Result()
	if err != nil {
		svc.restoreTGArmsOf(ctx, tg, time.Now()) // no trade: calls may be waiting
		return
	}
	var p strategy.TGPosition
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		log.Printf("[stratengine] tgsignal bad saved position: %v", err)
		return
	}
	rec, ok := svc.orderExecutor.GetEntryOrder(name, p.Arm.Call.Side())
	if !ok || svc.unqualifyToken(rec.Token) != p.Arm.FNOToken {
		log.Printf("[stratengine] %s saved position %s no longer held — dropped", name, p.Arm.FNOSymbol)
		svc.saveTGPosition(ctx, name)
		svc.restoreTGArmsOf(ctx, tg, time.Now())
		return
	}
	tg.Restore(p)
	svc.setLiveOrderFromPosition(name, &strategy.LiveFNOPosition{
		Side: p.Arm.Call.Side(), Token: p.Arm.FNOToken, EntryPrice: p.Entry, BestPrice: p.Best})
	svc.publishSubscriptionMode(ctx, tgExchType(p.Arm.FNOExchange), svc.fnoSubscribeMode(), p.Arm.FNOToken)
	log.Printf("[stratengine] %s restored %s entry=%d sl=%d target=%d", name, p.Arm.FNOSymbol, p.Entry, p.SL, p.Target)
}

// tgExchType is the Angel WS exchange type of an option segment.
func tgExchType(fnoExchange string) int {
	if t, ok := underlying.FNOExchTypeOf(fnoExchange); ok {
		return t
	}
	return underlying.Primary().FNOExchType
}

// tgReceipts remembers when tgsignal received each call, so every outcome
// can carry its time since receipt. Calls are few; entries older than a
// day are dropped on insert.
type tgReceipts struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (r *tgReceipts) put(key string, recv, now time.Time) {
	if recv.IsZero() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.at == nil {
		r.at = make(map[string]time.Time)
	}
	for k, t := range r.at {
		if now.Sub(t) > 24*time.Hour {
			delete(r.at, k)
		}
	}
	r.at[key] = recv
}

func (r *tgReceipts) get(key string) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.at[key]
	return t, ok
}

// tgContractRef is the option contract a call was armed on.
type tgContractRef struct {
	Exchange, Token string
	at              time.Time
}

// tgContracts maps call key → contract, so outcomes carry the token the
// dashboard shows a live price for. Entries older than a day are pruned.
type tgContracts struct {
	mu sync.Mutex
	m  map[string]tgContractRef
}

func (r *tgContracts) put(key string, c tgContractRef, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = make(map[string]tgContractRef)
	}
	for k, v := range r.m {
		if now.Sub(v.at) > 24*time.Hour {
			delete(r.m, k)
		}
	}
	c.at = now
	r.m[key] = c
}

func (r *tgContracts) get(key string) (tgContractRef, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.m[key]
	return c, ok
}

// tgEntryDropped forgets a Telegram entry whose exchange order ended
// without a fill (cancelled, expired, rejected, or a paper price above the
// cap), so the strategy does not think it holds the trade.
func (svc *Service) tgEntryDropped(sig model.Signal, reason string) {
	// Telegram and SR strategies forget the trade: the executor refused
	// or dropped the BUY, so nothing is held.
	if c := svc.entryCancellerFor(sig.StrategyName); c != nil {
		c.CancelEntry(sig.Side, reason)
	}
	// The BUY was journaled and shown: close it there too, or the
	// dashboard keeps an open row nothing holds. Not on this (order)
	// goroutine: the signal loop may be waiting on it.
	if svc.tfEngine != nil {
		go svc.tfEngine.SendSignal(entryDroppedExit(sig, reason))
	}
}

// tgHolds reports whether Telegram strategy name holds a position on side.
func (svc *Service) tgHolds(name string, side model.PositionSide) bool {
	tg := svc.tgByName(name)
	if tg == nil {
		return false
	}
	p := tg.Position()
	return p != nil && p.Arm.Call.Side() == side
}

// entryDroppedExit is the book-only EXIT for an entry that never filled.
func entryDroppedExit(sig model.Signal, reason string) model.Signal {
	return model.Signal{
		StrategyName: sig.StrategyName,
		Action:       model.ActionExit,
		Side:         sig.Side,
		Token:        sig.Token,
		Exchange:     sig.Exchange,
		FNOToken:     sig.FNOToken,
		FNOSymbol:    sig.FNOSymbol,
		Reason:       "ENTRY_REFUSED " + reason,
		BookOnly:     true,
	}
}

// tgFilled reports a Telegram strategy's entry fill to the review log,
// the last step of the call's latency timeline.
func (svc *Service) tgFilled(f orderexec.FillReport) {
	tg := svc.tgByName(f.Signal.StrategyName)
	if tg == nil {
		return
	}
	if f.Partial {
		if p := tg.Position(); p != nil {
			detail := fmt.Sprintf("paper %s sold %d lots (qty %d) at %d, %d lot(s) left for target %d",
				p.Arm.FNOSymbol, f.Signal.ExitLots, f.Qty, f.FillPricePaise, p.LotsLeft, p.Target)
			go svc.publishTGOutcome(context.Background(), p.Arm.Call.Key(), "PARTIAL_FILLED", detail)
		}
		return
	}
	if f.Direction != "BUY" {
		return
	}
	svc.setLiveOrderEntry(f.Signal.StrategyName, f.Signal.Side, f.FillPricePaise)
	tg.FillEntry(f.Signal.Side, f.FillPricePaise)
	p := tg.Position()
	if p == nil {
		return
	}
	if p.StopLowered && svc.orderExecutor != nil {
		// Filled below the call's entry: the exchange stop follows the
		// strategy's lower stop, once. Off this goroutine: fill reports run
		// under the executor's position lock, which LowerStopAfterFill
		// takes too (calling it here hung the channel's order worker).
		sig, sl := strategy.Signal{StrategyName: f.Signal.StrategyName, Side: p.Arm.Call.Side()}, p.SL
		go svc.orderExecutor.LowerStopAfterFill(sig, sl)
	}
	if p.LateApplied || p.Rebased {
		// The fill moved the levels: keep them across a restart.
		go svc.saveTGPosition(context.Background(), f.Signal.StrategyName)
	}
	mode := "paper"
	if f.Real {
		mode = "real"
	}
	detail := fmt.Sprintf("%s %s fill=%d qty=%d (signal premium %d)", mode, p.Arm.FNOSymbol, f.FillPricePaise, f.Qty, f.Signal.Price)
	go svc.publishTGOutcome(context.Background(), p.Arm.Call.Key(), "FILLED", detail)
}

// recvLagText is the send → receive time for a log line: the clock-
// corrected range when tgsignal measured it, else the raw difference.
func recvLagText(sent, recv time.Time, lagMS int64) string {
	if lagMS > 0 {
		lo, hi := model.TGRecvLagRange(lagMS)
		return fmt.Sprintf("%d–%dms (clock-corrected, 1s send clock)", lo, hi)
	}
	return fmt.Sprintf("%dms (raw, 1s send clock)", recv.Sub(sent).Milliseconds())
}

// syncTGLevels moves the exchange order of a Telegram trade to the
// strategy's stop and target (a real position's stop order; never lower).
func (svc *Service) syncTGLevels(name string) {
	tg := svc.tgByName(name)
	if tg == nil || svc.orderExecutor == nil {
		return
	}
	p := tg.Position()
	if p == nil {
		return
	}
	stop, target := tg.ExitLevels()
	sig := strategy.Signal{StrategyName: name, Side: p.Arm.Call.Side()}
	svc.orderExecutor.MoveStop(sig, stop)
	svc.orderExecutor.SetTarget(sig, target)
}

// tgReleaseAfter is how long a call's contract keeps streaming after the
// call ended (exit fills and the dashboard's last price settle first).
var tgReleaseAfter = time.Minute

// releaseTGContractLater unsubscribes the option contract of an ended
// call after tgReleaseAfter, unless a Telegram call or trade still uses
// it.
func (svc *Service) releaseTGContractLater(callKey string) {
	c, ok := svc.tgContracts.get(callKey)
	if !ok || c.Token == "" || svc.redisWriter == nil {
		return
	}
	time.AfterFunc(tgReleaseAfter, func() {
		if svc.tgUsesToken(c.Token) {
			return
		}
		svc.publishUnsubscribe(context.Background(), tgExchType(c.Exchange), svc.fnoSubscribeMode(), c.Token)
		log.Printf("[stratengine] 📉 telegram call %s ended: contract %s:%s unsubscribed", callKey, c.Exchange, c.Token)
	})
}

// tgUsesToken reports whether a waiting call or an open trade of any
// Telegram strategy is on token.
func (svc *Service) tgUsesToken(token string) bool {
	for _, tg := range svc.tgAll() {
		if p := tg.Position(); p != nil && p.Arm.FNOToken == token {
			return true
		}
		for _, a := range tg.Arms() {
			if a.FNOToken == token {
				return true
			}
		}
	}
	return false
}
