package stratengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/pkg/smartconnect"
)

// Past check (STRAT_TG_PAST_CHECK). When the caller signals (a new call, or
// "Active" / a price post on a waiting one) the option's last 10 finished
// one-minute candles are read one after another (readTrend) and reported on
// the call's timeline. Falling candles are a warning only: the check never
// holds, delays or cancels a buy.
//
// Candles are downloaded once per contract (while the LLM still reads a
// buy-on-price call, prepareTGCall) and then kept current from live prices
// (pastBook).

const (
	pastBars    = 10
	pastBarsMin = 3 // fewer say nothing about the direction
	// pastWindow is how far back candles are asked for: a contract with
	// few trades has gaps.
	pastWindow = 15 * time.Minute
	// pastTimeout is how long a check waits for the candles.
	pastTimeout = 2 * time.Second
	// pastFlatPct: a move of at most this % is no move.
	pastFlatPct = 1
)

// Outcome events of the past check; tgPastFalling is the warning.
const (
	tgPastCheck   = "PAST_CHECK"
	tgPastFalling = "PAST_FALLING"
)

type pastTrend string

const (
	trendRising  pastTrend = "rising"
	trendFalling pastTrend = "falling"
	trendFlat    pastTrend = "flat"
	trendUnknown pastTrend = "unknown"
)

// pastMove is the move the newest candle belongs to, in closes (paise).
type pastMove struct {
	bars int
	from int64 // close the move started at (the low before a rise, the high before a fall)
	now  int64 // newest close
}

// readTrend reads the last pastBars closes (paise, oldest first) candle by
// candle and returns the direction after the newest one. A close more than
// pastFlatPct below the highest close of the current rise turns it into a
// fall; one more than pastFlatPct above the lowest close of the current
// fall turns it into a rise. Smaller moves keep the direction.
func readTrend(closes []int64) (pastTrend, pastMove) {
	if len(closes) > pastBars {
		closes = closes[len(closes)-pastBars:]
	}
	if len(closes) < pastBarsMin {
		return trendUnknown, pastMove{bars: len(closes)}
	}
	t, from := trendFlat, closes[0]
	high, low := closes[0], closes[0] // of the current move
	for _, c := range closes[1:] {
		high, low = max(high, c), min(low, c)
		switch {
		case t != trendFalling && (high-c)*100 > high*pastFlatPct:
			t, from, low = trendFalling, high, c
		case t != trendRising && (c-low)*100 > low*pastFlatPct:
			t, from, high = trendRising, low, c
		}
	}
	return t, pastMove{bars: len(closes), from: from, now: closes[len(closes)-1]}
}

var errPastDropped = errors.New("the call ended")

// loadPast starts (or joins) the download of a contract's candles.
func (svc *Service) loadPast(exchange, token string, now time.Time) <-chan struct{} {
	get := svc.tgCloses
	if get == nil {
		get = svc.brokerCloses
	}
	return svc.pastBook.load(pastKey(exchange, token), now, func() ([]pastClose, error) { return get(exchange, token, now) })
}

// pastRead reads a contract's trend and its text for the timeline: from
// memory at once when pastBook has them, else it blocks up to pastTimeout for the
// download, so never call it unready on a loop, tick or order path.
func (svc *Service) pastRead(exchange, token string) (pastTrend, string) {
	start := time.Now()
	key := pastKey(exchange, token)
	closes, ok := svc.pastBook.ready(key, start)
	var err error
	if !ok {
		select {
		case <-svc.loadPast(exchange, token, start):
			closes, err = svc.pastBook.result(key, time.Now())
		case <-time.After(pastTimeout):
			err = fmt.Errorf("no answer within %s", pastTimeout)
		}
	}
	took := time.Since(start)
	if svc.orderExecutor != nil {
		svc.orderExecutor.ObserveStage("tg_past_check", took)
	}
	checked := fmt.Sprintf(" (checked in %d ms)", took.Milliseconds())
	if err != nil {
		return trendUnknown, fmt.Sprintf("past candles not available (%v): following the caller", err) + checked
	}
	t, m := readTrend(closes)
	if t == trendUnknown {
		return t, fmt.Sprintf("past candles not available (only %d): following the caller", len(closes)) + checked
	}
	return t, fmt.Sprintf("last %d candles: %s from %d, now %d", m.bars, t, m.from, m.now) + checked
}

// startPastCheck reads a call's past candles in the background and reports
// them on its timeline, falling ones as a warning. Nothing waits for it and
// it changes no call, order or stop.
func (svc *Service) startPastCheck(ctx context.Context, callKey, exchange, token string) {
	if !svc.cfg.TGPastCheck {
		return
	}
	go func() {
		t, detail := svc.pastRead(exchange, token)
		event := tgPastCheck
		if t == trendFalling {
			event = tgPastFalling
		}
		log.Printf("[stratengine] 🕯 telegram call %s: %s", callKey, detail)
		svc.publishTGOutcome(ctx, callKey, event, detail)
	}()
}

// tgPrepareLoop gets the contract of a call ready while tgsignal's LLM
// still checks it (model.TGPrepareChannel).
func (svc *Service) tgPrepareLoop(ctx context.Context) {
	if !svc.cfg.TGPastCheck {
		return
	}
	svc.tgSubscribe(ctx, model.TGPrepareChannel, func(payload string) {
		var call model.TGSignal
		if err := json.Unmarshal([]byte(payload), &call); err != nil {
			log.Printf("[stratengine] tgprepare bad payload: %v", err)
			return
		}
		if err := svc.prepareTGCall(ctx, call, time.Now()); err != nil {
			log.Printf("[stratengine] telegram call %s not prepared: %v", call.Key(), err)
		}
	})
}

// tgPrepareKeep is how long a prepared contract waits for its call.
var tgPrepareKeep = 2 * time.Minute

// prepareTGCall streams the call's contract and downloads its past candles.
// It arms and buys nothing; the contract is released when no call follows.
func (svc *Service) prepareTGCall(ctx context.Context, call model.TGSignal, now time.Time) error {
	if err := call.Validate(); err != nil {
		return err
	}
	switch {
	case call.ForNextDay:
		return errors.New("next-day call")
	case svc.tgIsPaused(call.ChatID):
		return errors.New("channel paused")
	case !markethours.IsMarketOpen(now):
		return errors.New("market closed")
	}
	prof, info, err := svc.tgContract(call, now)
	if err != nil {
		return err
	}
	svc.subscribeTGContract(ctx, prof, info.Token)
	svc.loadPast(prof.FNOExchange, info.Token, now)
	svc.releaseContractAfter(tgPrepareKeep, tgContractRef{Exchange: prof.FNOExchange, Token: info.Token}, call.Key())
	return nil
}

// brokerCloses downloads the closes (paise, oldest first) of a contract's
// recent one-minute candles.
func (svc *Service) brokerCloses(exchange, token string, now time.Time) ([]pastClose, error) {
	params := map[string]any{
		"exchange": exchange, "symboltoken": token, "interval": "ONE_MINUTE",
		"fromdate": now.Add(-pastWindow).In(markethours.IST).Format("2006-01-02 15:04"),
		"todate":   now.In(markethours.IST).Format("2006-01-02 15:04"),
	}
	sm := svc.candleSession()
	if sm == nil {
		return nil, errors.New("no broker session")
	}
	return svc.candleRate.closes(func() (map[string]any, error) { return sm.GetCandleData(params) }, time.Now().Add(pastTimeout))
}

// candleGap is the least time between two candle calls. Angel allows about
// 3 a second, shared with the other services on the same key, so a refused
// call is tried again after the same gap.
var candleGap = 400 * time.Millisecond

// candlePacer spaces the candle calls of this process.
type candlePacer struct {
	mu   sync.Mutex
	last time.Time
}

func (p *candlePacer) wait() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if d := candleGap - time.Since(p.last); d > 0 {
		time.Sleep(d)
	}
	p.last = time.Now()
}

// closes calls get, again while Angel answers with its rate limit and there
// is time for another call before deadline.
func (p *candlePacer) closes(get func() (map[string]any, error), deadline time.Time) ([]pastClose, error) {
	for {
		p.wait()
		res, err := candleAnswer(get())
		if err == nil {
			return parseCloses(res), nil
		}
		if !isCandleRateLimit(err) || time.Until(deadline) < candleGap {
			return nil, err
		}
	}
}

func isCandleRateLimit(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "rate limit") || strings.Contains(m, "access rate") || strings.Contains(m, "too many requests") || strings.Contains(m, "429")
}

// candleSession is the session candles are read with: the order session
// with live orders, else the past check's own (startCandleSession).
func (svc *Service) candleSession() *smartconnect.SessionManager {
	if sm := svc.sessionManager.Load(); sm != nil {
		return sm
	}
	return svc.candleSM.Load()
}

// startCandleSession logs in a session used only to read candles, when
// there is no order session (paper mode). It never reaches the executor,
// so it cannot place an order.
func (svc *Service) startCandleSession(ctx context.Context) {
	c := svc.cfg
	if !c.TGPastCheck || svc.sessionManager.Load() != nil {
		return
	}
	if c.AngelAPIKey == "" || c.AngelClientID == "" || c.AngelPassword == "" || c.AngelTOTP == "" {
		log.Printf("[stratengine] 🕯 past check: no Angel credentials, calls follow the caller without it")
		return
	}
	sm := smartconnect.NewSessionManager(c.AngelAPIKey, c.AngelClientID, c.AngelPassword, c.AngelTOTP, false)
	for {
		err := sm.Login()
		if err == nil {
			break
		}
		log.Printf("[stratengine] 🕯 past check: Angel login failed, retrying in 1m: %v", err)
		if !sleepCtx(ctx, time.Minute) {
			return
		}
	}
	sm.Start()
	svc.candleSM.Store(sm)
	log.Printf("[stratengine] 🕯 past check: candle session ready")
	<-ctx.Done()
	sm.Stop()
}

func candleAnswer(res map[string]any, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	if ok, has := res["status"].(bool); has && !ok {
		return nil, fmt.Errorf("candle data: %v", res["message"])
	}
	return res, nil
}

// parseCloses reads the closes of Angel's [[ts, o, h, l, c, v], …] (rupees
// → paise).
func parseCloses(res map[string]any) []pastClose {
	rows, _ := res["data"].([]any)
	out := make([]pastClose, 0, len(rows))
	for _, r := range rows {
		a, ok := r.([]any)
		if !ok || len(a) < 5 {
			continue
		}
		s, _ := a[0].(string)
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			continue
		}
		if c, ok := a[4].(float64); ok && c > 0 {
			out = append(out, pastClose{at.Unix() / 60, int64(math.Round(c * 100))})
		}
	}
	return out
}
