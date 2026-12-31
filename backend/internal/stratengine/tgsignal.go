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
	redisstore "trading-systemv1/internal/store/redis"
	"trading-systemv1/internal/strategy"
	"trading-systemv1/internal/underlying"

	goredis "github.com/go-redis/redis/v8"
)

// tgSignalMaxAge drops calls that sat on the bus (stratengine down or
// slow); the tgsignal service already drops old Telegram messages.
const tgSignalMaxAge = 2 * time.Minute

// tgSignalLoop and tgFollowUpLoop read the two older streams
// (STRAT_TG_EVENTS=off; else tgEventLoop).
func (svc *Service) tgSignalLoop(ctx context.Context) {
	svc.tgStream(ctx, model.TGSignalStream, model.TGSignalStreamLastKey, func(p string) { svc.onTGSignal(ctx, p) })
}

func (svc *Service) tgFollowUpLoop(ctx context.Context) {
	svc.tgStream(ctx, model.TGFollowUpStream, model.TGFollowUpStreamLastKey, func(p string) { svc.onTGFollowUp(ctx, p) })
}

// onTGSignal arms a call.
func (svc *Service) onTGSignal(ctx context.Context, payload string) {
	var call model.TGSignal
	if err := json.Unmarshal([]byte(payload), &call); err != nil {
		log.Printf("[stratengine] tgsignal bad payload: %v", err)
		return
	}
	now := svc.now()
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
	if err != nil && call.Edited && tg.Holds(call.Key()) {
		res = strategy.TGEditIgnored
	}
	if err != nil && res == strategy.TGEditIgnored {
		// An edit of a call we hold: the trade goes on, so this is
		// not a refusal (that would close the call's context).
		log.Printf("[stratengine] ✏️ telegram call %s edit ignored: %v", call.Key(), err)
		svc.publishTGOutcome(ctx, call.Key(), strategy.TGEditIgnored, err.Error())
		svc.operatorAlert(fmt.Sprintf("Telegram %s: %v", call.Key(), err))
		return
	}
	if err != nil && call.Edited && tg.RemoveWaiting(call.Key(), "caller edited the call, the edit cannot be traded: "+err.Error()) {
		// The old levels are not the caller's any more: they must not buy.
		svc.saveTGArms(ctx, tg.Name())
		svc.operatorAlert(fmt.Sprintf("Telegram %s: edited call dropped, not bought: %v", call.Key(), err))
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
}

// onTGFollowUp applies the caller's reply (exit, SL hit, SL cost).
func (svc *Service) onTGFollowUp(ctx context.Context, payload string) {
	var f model.TGFollowUp
	if err := json.Unmarshal([]byte(payload), &f); err != nil {
		log.Printf("[stratengine] tgfollowup bad payload: %v", err)
		return
	}
	now := svc.now()
	svc.observeTGStages(f.SentAt, f.ReceivedAt, f.PublishedAt, now, f.RecvLagMS)
	if !f.PublishedAt.IsZero() {
		log.Printf("[stratengine] ⏱ telegram follow-up %s %s: sent→recv %s, recv→publish %.1fms, publish→here %.1fms",
			f.Key(), f.Action, recvLagText(f.SentAt, f.ReceivedAt, f.RecvLagMS),
			float64(f.PublishedAt.Sub(f.ReceivedAt).Microseconds())/1000, float64(now.Sub(f.PublishedAt).Microseconds())/1000)
	}
	svc.applyTGFollowUp(ctx, f, now)
}

// applyTGFollowUp hands a follow-up to its strategy, reports the result and
// sends the signal it made.
func (svc *Service) applyTGFollowUp(ctx context.Context, f model.TGFollowUp, now time.Time) {
	replaced := svc.tgForChat(f.ChatID).IsAside(f.CallKey())
	sig, res, err := svc.tgFollowUp(f, now)
	key := f.CallKey()
	if key == "" {
		key = f.Key()
	}
	if err != nil {
		log.Printf("[stratengine] ↩️ telegram follow-up %s ignored: %v", f.Key(), err)
		svc.publishTGOutcome(ctx, key, "FOLLOW_UP_IGNORED", fmt.Sprintf("%s (%s): %v", f.Action, f.Key(), err))
		if f.Late() {
			svc.operatorAlert(fmt.Sprintf("Telegram %s: late exit %q not acted on (%v); check the trade", key, f.Text, err))
		}
		return
	}
	log.Printf("[stratengine] ↩️ telegram follow-up %s → %s %s", f.Key(), f.Action, res)
	if f.Action == model.TGActivate && res != strategy.TGConfirmedHeld { // a warning only, behind the buy
		if c, ok := svc.tgContracts.get(key); ok {
			if replaced { // its contract may have been released meanwhile
				defer svc.subscribeContract(ctx, c)
			}
			defer svc.startPastCheck(ctx, key, c.Exchange, c.Token)
		}
	}
	if sig != nil && sig.Action == strategy.ActionExit {
		svc.sendTGExit(ctx, f, *sig)
		return
	}
	if sig != nil {
		svc.tfEngine.SendSignal(*sig)
		return // handleSignal saves the position
	}
	svc.buyWithoutPrice(svc.tgForChat(f.ChatID), key)
	svc.saveTGPosition(ctx, svc.tgForChat(f.ChatID).Name())
}

// buyWithoutPrice covers a confirmed call whose contract has no price yet:
// its first tick checks the call and buys. A feed that stays silent does not
// block the caller's signal.
func (svc *Service) buyWithoutPrice(tg *strategy.TelegramSignal, key string) {
	if !tg.AwaitsPrice(key) {
		return
	}
	time.AfterFunc(strategy.TGPriceWait, func() {
		if sig := tg.BuyUnpriced(key, svc.now()); sig != nil {
			svc.tfEngine.SendSignal(*sig)
		}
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

// tgFollowUp checks a follow-up's age and hands it to the strategy. One
// that ends the call (an exit or a cancel) is never too old within its day:
// read back from the stream after a restart it still closes the trade, or
// stops a restored waiting call from buying. It also removes a call parked
// for the next session. Other follow-ups older than tgSignalMaxAge are
// refused.
func (svc *Service) tgFollowUp(f model.TGFollowUp, now time.Time) (*strategy.Signal, string, error) {
	if !f.ReceivedAt.IsZero() && now.Sub(f.ReceivedAt) > tgSignalMaxAge && !(f.Action.Closes() && sameISTDay(f.ReceivedAt, now)) {
		return nil, "", fmt.Errorf("stale follow-up from %s", f.ReceivedAt.Format(time.RFC3339))
	}
	if f.Late() && now.After(f.LateUntil) {
		return nil, "", fmt.Errorf("late exit past its limit %s", f.LateUntil.In(istZone).Format("15:04:05"))
	}
	tg := svc.tgForChat(f.ChatID)
	sig, res, err := tg.FollowUp(f)
	if err == nil || !f.Action.Closes() || f.Late() {
		return sig, res, err
	}
	// Neither held nor waiting: it may be parked for the next session. The
	// lock waits out an arming at the open, after which the call is in the
	// strategy: hence the second try.
	svc.parkMu.Lock()
	defer svc.parkMu.Unlock()
	dropped, perr := svc.cancelParked(f)
	switch {
	case perr != nil:
		return nil, "", fmt.Errorf("%v; %w", err, perr)
	case dropped:
		return nil, "DROPPED", nil
	}
	return tg.FollowUp(f)
}

var istZone = time.FixedZone("IST", 5*3600+1800)

func sameISTDay(a, b time.Time) bool {
	return a.In(istZone).Format("2006-01-02") == b.In(istZone).Format("2006-01-02")
}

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
	redisstore.FollowStream(ctx, client, "stratengine", stream, lastKey, handle)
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
	// The caller's edit of a call we still wait on changes that call: it is
	// no new call, so a paused channel or a late read does not refuse it.
	tg := svc.tgForChat(call.ChatID)
	editWaiting := call.Edited && tg.Waits(call.Key())
	if svc.tgIsPaused(call.ChatID) && !editWaiting {
		return "", fmt.Errorf("channel %d is paused on the dashboard", call.ChatID)
	}
	// BTST / "for tomorrow": trade it only if the channel opted in on the
	// dashboard (default off). When on, park it and arm at the next
	// session's open (nextDayArmLoop) instead of trading it today.
	if call.ForNextDay {
		if !svc.tgAllowsBTST(call.ChatID) {
			return "", fmt.Errorf("next-day/BTST call: channel %d does not trade BTST (enable it on the dashboard)", call.ChatID)
		}
		if call.Edited && tg.Holds(call.Key()) {
			return "", fmt.Errorf("caller edited the held call to a next-day call; position kept")
		}
		if err := svc.parkNextDay(ctx, call); err != nil {
			return "", fmt.Errorf("park next-day call: %w", err)
		}
		if tg.RemoveWaiting(call.Key(), "") {
			svc.saveTGArms(ctx, tg.Name()) // not bought today any more
		}
		return strategy.TGParked, nil
	}
	if !call.ReceivedAt.IsZero() && now.Sub(call.ReceivedAt) > tgSignalMaxAge && !editWaiting {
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
	if old, ok := svc.tgContracts.get(call.Key()); ok && old.Token != info.Token {
		// The caller's edit names another contract.
		svc.releaseContractAfter(tgReleaseAfter, old, call.Key())
	}
	svc.tgContracts.put(call.Key(), tgContractRef{Exchange: prof.FNOExchange, Token: info.Token}, now)
	svc.subscribeTGContract(ctx, prof, info.Token)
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
	if sig := tg.ReplaceResting(arm); sig != nil {
		// The caller edited the call before our entry filled: cancel that
		// entry (exit of a resting order) and wait for a new Active.
		svc.tfEngine.SendSignal(*sig)
		if m := tg.MissingLevels(call.Key()); m != "" {
			svc.publishTGOutcome(ctx, call.Key(), strategy.TGLevelsMissing, strategy.WaitingForLevels(m))
		}
		svc.startPastCheck(ctx, call.Key(), prof.FNOExchange, info.Token)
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
	if res == strategy.TGSuperseded { // an edit of a replaced call
		detail = fmt.Sprintf("%s above %s SL %d: edited, still replaced by a newer call", info.Symbol, entry, call.SLPaise)
		svc.releaseTGContractLater(call.Key())
	}
	if res != strategy.TGSLRaised { // the strategy reports its own SL moves
		svc.publishTGOutcome(ctx, call.Key(), res, detail)
	}
	log.Printf("[stratengine] 📨 telegram call %s %s: %s", call.Key(), res, detail)
	if m := tg.MissingLevels(call.Key()); m != "" {
		svc.publishTGOutcome(ctx, call.Key(), strategy.TGLevelsMissing, strategy.WaitingForLevels(m))
	}
	svc.buyWithoutPrice(tg, call.Key()) // an edit gave a confirmed call its levels
	if res != strategy.TGSLRaised && res != strategy.TGSuperseded {
		svc.startPastCheck(ctx, call.Key(), prof.FNOExchange, info.Token)
	}
	return res, nil
}

// subscribeTGContract asks mdengine for the contract's live prices.
func (svc *Service) subscribeTGContract(ctx context.Context, prof underlying.Profile, token string) {
	if svc.subscribeHook != nil {
		svc.subscribeHook([]string{token})
	} else if svc.redisWriter != nil {
		svc.publishSubscriptionMode(ctx, prof.FNOExchType, svc.fnoSubscribeMode(), token)
	}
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
func (svc *Service) publishTGOutcomeAt(_ context.Context, at time.Time, callKey, event, detail string) {
	if svc.tgOutcomeHook != nil {
		svc.tgOutcomeHook(callKey, event, detail)
	}
	svc.queueTGOutcome(at, callKey, event, detail)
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
	switch event {
	case strategy.TGArmed, strategy.TGReplaced:
		if svc.cfg.TGArmMin > 0 {
			o.ArmUntil = now.Add(time.Duration(svc.cfg.TGArmMin) * time.Minute)
		}
	case "EXIT":
		o.ExitKind = exitKindOf(detail)
	}
	return o
}

// publishTGOutcomeAsync is the event callback of the Telegram strategy
// called name: it runs under the strategy lock, so it must not block.
func (svc *Service) publishTGOutcomeAsync(name, callKey, event, detail string) {
	// Queued here, so tgsignal reads the events in the order they happened;
	// the saves below run on their own goroutine.
	svc.queueTGOutcome(time.Now(), callKey, event, detail)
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
		case "DROPPED", "REFUSED", "ENTRY_REFUSED", "EXIT", strategy.TGSuperseded:
			svc.releaseTGContractLater(callKey)
		}
		if svc.tgOutcomeHook != nil {
			svc.tgOutcomeHook(callKey, event, detail)
		}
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
		// Exit sent, not done: the trade stays saved until the executor has
		// closed it, or a crash now would leave the position unwatched
		// (settleTGExits removes it).
		if svc.tgExitOpenOf(name) || svc.executorHolds(name) {
			return
		}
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
	for key, arms := range map[string][]strategy.TGArm{model.TGArmsKeyFor(name): tg.Arms(), model.TGAsideKeyFor(name): tg.Aside()} {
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
}

// restoreTGAside reinstates the replaced calls the caller may still reply to.
func (svc *Service) restoreTGAside(ctx context.Context, tg *strategy.TelegramSignal, now time.Time) {
	if svc.redisWriter == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := svc.redisWriter.Client().Get(ctx, model.TGAsideKeyFor(tg.Name())).Result()
	if err != nil {
		return
	}
	var arms []strategy.TGArm
	if err := json.Unmarshal([]byte(raw), &arms); err != nil {
		log.Printf("[stratengine] tgsignal bad saved replaced calls: %v", err)
		return
	}
	tg.RestoreAside(arms, now)
	for _, a := range tg.Aside() {
		svc.tgContracts.put(a.Call.Key(), tgContractRef{Exchange: a.FNOExchange, Token: a.FNOToken}, now)
	}
}

// subscribeContract asks mdengine for contract c's live prices.
func (svc *Service) subscribeContract(ctx context.Context, c tgContractRef) {
	if svc.subscribeHook != nil {
		svc.subscribeHook([]string{c.Token})
	} else if svc.redisWriter != nil {
		svc.publishSubscriptionMode(ctx, tgExchType(c.Exchange), svc.fnoSubscribeMode(), c.Token)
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
		svc.subscribeContract(ctx, tgContractRef{Exchange: a.FNOExchange, Token: a.FNOToken})
		log.Printf("[stratengine] %s restored waiting call %s %s (armed %s, active=%v)",
			tg.Name(), a.Call.Key(), a.FNOSymbol, a.ArmedAt.Format("15:04:05"), a.Active)
	}
	if len(kept) != len(arms) {
		svc.saveTGArms(ctx, tg.Name())
	}
}

// executorHolds reports whether the executor has a position of strategy name.
func (svc *Service) executorHolds(name string) bool {
	if svc.orderExecutor == nil {
		return false
	}
	_, call := svc.orderExecutor.GetEntryOrder(name, model.SideCall)
	_, put := svc.orderExecutor.GetEntryOrder(name, model.SidePut)
	return call || put
}

// restoreTGPosition reinstates each Telegram strategy's saved trade when
// the executor still holds it, so its stop keeps working after a restart.
func (svc *Service) restoreTGPosition(ctx context.Context) {
	for _, tg := range svc.tgAll() {
		svc.restoreTGPositionOf(ctx, tg)
	}
}

// restoreTGPositionOf restores tg's trade or waiting calls and sends an exit
// of it that the restart interrupted.
func (svc *Service) restoreTGPositionOf(ctx context.Context, tg *strategy.TelegramSignal) {
	svc.restoreTGAside(ctx, tg, time.Now()) // first: restoring the waiting calls saves both
	svc.restoreTGTradeOf(ctx, tg)
	svc.seedTGStates(tg)
	svc.resumePendingExits(ctx, tg, svc.now())
}

func (svc *Service) restoreTGTradeOf(ctx context.Context, tg *strategy.TelegramSignal) {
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
	if rec.ExitOrderID != "" {
		// Its SELL is at the broker and the executor follows it: the
		// strategy had let go of the trade.
		svc.noteTGExit(name, p.Arm.Call.Side(), model.TGFollowUp{}, true)
		svc.restoreTGArmsOf(ctx, tg, time.Now())
		return
	}
	tg.Restore(p)
	if p.Resting && !rec.Pending {
		// Filled, but the fill was not saved with the trade.
		tg.FillEntry(p.Arm.Call.Side(), rec.Price)
	}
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
	key := f.Signal.CallKey
	if f.Direction != "BUY" {
		if _, late := svc.tgLateFills.LoadAndDelete(key); late {
			go svc.publishTGOutcome(context.Background(), key, "EXIT",
				fmt.Sprintf("sold at %d: the order had filled just before it was withdrawn", f.FillPricePaise))
		}
		return
	}
	mode := "paper"
	if f.Real {
		mode = "real"
	}
	if held := tg.Position(); key != "" && (held == nil || held.Arm.Call.Key() != key) {
		// The strategy withdrew this entry while it was filling; the
		// executor sells it. Report both, or a bought trade shows as
		// "not filled".
		svc.tgLateFills.Store(key, true)
		go svc.publishTGOutcome(context.Background(), key, "FILLED",
			fmt.Sprintf("%s %s fill=%d qty=%d (signal premium %d)", mode, f.Signal.FNOSymbol, f.FillPricePaise, f.Qty, f.Signal.Price))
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
	// Keep the fill (no longer resting) and its levels across a restart.
	go svc.saveTGPosition(context.Background(), f.Signal.StrategyName)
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
	if ok {
		svc.releaseContractAfter(tgReleaseAfter, c, callKey)
	}
}

// releaseContractAfter forgets contract c of call callKey after d, unless a
// Telegram call or trade uses it then: its past candles and its live
// prices.
func (svc *Service) releaseContractAfter(d time.Duration, c tgContractRef, callKey string) {
	if c.Token == "" {
		return
	}
	time.AfterFunc(d, func() {
		if svc.tgUsesToken(c.Token) {
			return
		}
		svc.pastBook.drop(pastKey(c.Exchange, c.Token))
		if svc.redisWriter == nil {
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
