package stratengine

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/metrics"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/notification"
	"trading-systemv1/internal/oms"
	"trading-systemv1/internal/orderexec"
	"trading-systemv1/internal/portfolio"
	"trading-systemv1/internal/strategy"
	"trading-systemv1/pkg/smartconnect"

	goredis "github.com/go-redis/redis/v8"
)

const (
	tradingConfigKey     = model.TradingConfigKey
	tradingConfigChannel = model.TradingConfigChannel

	positionReconcileInterval = 60 * time.Second
)

// killSwitchActive reports whether new entries are blocked. STRAT_KILL_SWITCH
// (env) is a floor the dashboard cannot lift; the dashboard toggle adds to it.
func (svc *Service) killSwitchActive() bool {
	return svc.cfg.KillSwitch || svc.uiKillSwitch.Load() || svc.reconcileHalt.Load()
}

// applyTradingConfig applies a trading config published by the gateway
// (POST /api/trading/config, dashboard login). Honoured: the kill switch,
// the lots per trade (lots.go) and the Real orders switch (realOrders),
// which arms or disarms real orders (liveboot.go). The rest stays env-only.
func (svc *Service) applyTradingConfig(data []byte) {
	var cfg struct {
		KillSwitch *bool `json:"killSwitch"`
		RealOrders *bool `json:"realOrders"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		log.Printf("[stratengine] ⚠️  bad trading config payload: %v", err)
		return
	}
	if cfg.KillSwitch != nil {
		if prev := svc.uiKillSwitch.Swap(*cfg.KillSwitch); prev != *cfg.KillSwitch {
			log.Printf("[stratengine] 🛑 dashboard kill switch → %v (effective=%v)", *cfg.KillSwitch, svc.killSwitchActive())
		}
	}
	svc.applyLots(lotsOf(data)) // before real orders can be switched on
	if cfg.RealOrders != nil && svc.orderExecutor != nil {
		if *cfg.RealOrders {
			go svc.enableRealOrders() // logs in to Angel: never on the message loop
		} else {
			svc.disableRealOrders()
		}
	}
}

// configUpdateLoop loads the persisted trading config, then follows live
// updates on cmd:config_update, resubscribing if the subscription drops.
func (svc *Service) configUpdateLoop(ctx context.Context) {
	client := svc.redisWriter.Client()

	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	if data, err := client.Get(cctx, tradingConfigKey).Bytes(); err == nil {
		svc.applyTradingConfig(data)
	}
	cancel()

	backoff := time.Second
	for ctx.Err() == nil {
		sub := client.Subscribe(ctx, tradingConfigChannel)
		for msg := range sub.Channel() {
			backoff = time.Second
			svc.applyTradingConfig([]byte(msg.Payload))
		}
		_ = sub.Close()
		if ctx.Err() != nil {
			return
		}
		log.Printf("[stratengine] ⚠️  %s subscription closed — resubscribing in %s", tradingConfigChannel, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// startMetrics tracks the order-path gauges (circuit breaker, rate limiter),
// serves them on cfg.MetricsAddr when set, and publishes a snapshot to Redis
// for the dashboard Health page. Returns a stop func.
func (svc *Service) startMetrics() func() {
	// Own registry: only order-path series, so stratengine doesn't export
	// zero-valued mdengine_* metrics that would pollute the dashboard.
	m, reg := metrics.NewOrderMetrics()
	svc.orderExecutor.AttachMetrics(m)

	var srv *metrics.Server
	if svc.cfg.MetricsAddr != "" {
		srv = metrics.NewServerWithRegistry(svc.cfg.MetricsAddr, metrics.NewHealthStatus(), reg)
		srv.Start()
	}

	var rdb *goredis.Client
	if svc.redisWriter != nil {
		rdb = svc.redisWriter.Client()
	}

	// Refresh breaker/limiter gauges between orders so the dashboard never
	// shows a stale "open" breaker or an old window count, then publish.
	const interval = 5 * time.Second
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		var lots lotView
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			svc.orderExecutor.ReportMetrics()
			if rdb == nil {
				continue
			}
			snap := m.OrderSnapshot()
			snap.OrderWS = svc.orderWS.snapshot()
			snap.PlaceAck = svc.orderExecutor.PlaceAckSnapshot()
			snap.LiveArmed = svc.liveOn()
			snap.RealOn = svc.liveOn() && !svc.orderExecutor.RealEntriesOff()
			snap.Arming = svc.live.arming.Load()
			snap.ArmError = svc.armError()
			snap.CanArm = svc.hasAngelCreds()
			snap.Lots = lots.get(svc, time.Now())
			ip := svc.serverIP.snapshot(registeredIP())
			snap.ServerIP = &ip
			snap.UpdatedAt = metrics.Stamp()
			data, err := json.Marshal(snap)
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = rdb.Set(ctx, metrics.SnapshotKeyStratEngine, data, metrics.SnapshotTTL(interval)).Err()
			cancel()
		}
	}()
	return func() {
		close(done)
		if srv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			srv.Stop(ctx)
		}
	}
}

// orderQueueDepth bounds each strategy's pending-order queue. Signals are
// a few per minute at most; a full queue means the executor is wedged.
const orderQueueDepth = 256

// dispatchOrder hands a signal to its strategy's order worker and returns
// at once, so a slow order (fill confirmation, background settling) never
// stalls the signal loop or another strategy's exits. Orders of one
// strategy run strictly in arrival order, so a reverse EXIT always
// completes before its BUY.
func (svc *Service) dispatchOrder(ctx context.Context, sig strategy.Signal) {
	svc.orderQueuesMu.Lock()
	if svc.orderQueues == nil {
		svc.orderQueues = make(map[string]chan strategy.Signal)
	}
	q, ok := svc.orderQueues[sig.StrategyName]
	if !ok {
		q = make(chan strategy.Signal, orderQueueDepth)
		svc.orderQueues[sig.StrategyName] = q
		go svc.orderWorker(ctx, q)
	}
	svc.orderQueuesMu.Unlock()

	select {
	case q <- sig:
	default:
		// Never drop an exit: wait for room. Entries on a wedged queue are
		// dropped with an alert.
		if sig.Action == strategy.ActionBuy {
			svc.operatorAlert("order queue full for " + sig.StrategyName + " — entry dropped; executor may be stuck")
			svc.cancelStrategyEntry(ctx, sig, "order queue full", time.Now())
			return
		}
		svc.operatorAlert("order queue full for " + sig.StrategyName + " — exit waiting; executor may be stuck")
		select {
		case q <- sig:
		case <-ctx.Done():
		}
	}
}

func (svc *Service) orderWorker(ctx context.Context, q <-chan strategy.Signal) {
	run := svc.orderRunner
	if run == nil {
		run = svc.executeAndPersist
	}
	for {
		select {
		case <-ctx.Done():
			return
		case sig := <-q:
			run(ctx, sig)
		}
	}
}

// operatorAlert sends a situation that needs a human to the configured
// notifier (webhook/Telegram) as CRITICAL. Delivery runs off the caller's
// goroutine with a timeout so a slow webhook never stalls the order path.
func (svc *Service) operatorAlert(msg string) {
	svc.notifyAsync(notification.Alert{
		Level:   notification.AlertCritical,
		Title:   "Trading: operator action needed",
		Message: msg,
	})
}

// notifyAsync delivers alert off the caller's goroutine with a timeout, so
// a slow webhook never stalls the signal loop or the order path.
func (svc *Service) notifyAsync(alert notification.Alert) {
	if svc.notifier == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := svc.notifier.Send(ctx, alert); err != nil {
			log.Printf("[stratengine] ⚠️  alert delivery failed: %v (alert: %s)", err, alert.Message)
		}
	}()
}

// orderStreamAlertAfter is how long the order-status socket may stay down
// before the operator is told. Fills still arrive by REST meanwhile.
const orderStreamAlertAfter = 2 * time.Minute

// keepWarmEvery keeps the Angel HTTPS connection open between orders: the
// pool drops a connection idle for 90s, and a cold one adds a TCP+TLS
// handshake to the next order.
const keepWarmEvery = 30 * time.Second

// startKeepWarm pings the broker API host every keepWarmEvery while live
// orders are on.
func (svc *Service) startKeepWarm(ctx context.Context) {
	if !svc.live.warmStarted.CompareAndSwap(false, true) {
		return
	}
	sm := svc.sessionManager.Load()
	if !svc.liveOn() || sm == nil {
		svc.live.warmStarted.Store(false)
		return
	}
	go func() {
		t := time.NewTicker(keepWarmEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if c := sm.GetClient(); c != nil {
					c.WarmOnce()
				}
			}
		}
	}()
}

// startOrderStream follows Angel's order-status socket (STRAT_ORDER_WS) and
// feeds its pushes to the executor, so fills and stop hits are seen at once
// instead of at the next order-book poll. REST polling stays as the
// fallback. Live sessions only: paper never connects (Angel allows 3
// sockets per client code).
func (svc *Service) startOrderStream(ctx context.Context) {
	if !svc.cfg.OrderStream {
		svc.orderWS.setStatus(orderWSOff)
		return
	}
	sm := svc.sessionManager.Load()
	if !svc.liveOn() || sm == nil {
		svc.orderWS.setStatus(orderWSPaper)
		log.Printf("[stratengine] order-status socket off (paper mode or no live session)")
		return
	}
	if !svc.live.streamStarted.CompareAndSwap(false, true) {
		return
	}
	stream := smartconnect.NewOrderStream(func() string {
		if c := sm.GetClient(); c != nil {
			return c.GetAccessToken()
		}
		return ""
	}, func(orderData map[string]any) {
		svc.orderWS.onPush()
		svc.orderExecutor.HandleOrderUpdate(orderData)
	})
	stream.OnError = svc.orderWS.onError

	var mu sync.Mutex
	var downTimer *time.Timer
	stream.OnState = func(up bool) {
		svc.orderWS.onState(up)
		mu.Lock()
		defer mu.Unlock()
		if up {
			if downTimer != nil && !downTimer.Stop() {
				svc.notifyAsync(notification.Alert{Level: notification.AlertInfo,
					Title: "Order-status socket back", Message: "Order-status socket reconnected"})
			}
			downTimer = nil
			return
		}
		if downTimer == nil {
			downTimer = time.AfterFunc(orderStreamAlertAfter, func() {
				svc.notifyAsync(notification.Alert{Level: notification.AlertWarning,
					Title:   "Order-status socket down",
					Message: "Order-status socket down for " + orderStreamAlertAfter.String() + " — fills fall back to order-book polling (stop hits seen within 60s)"})
			})
		}
	}
	log.Printf("[stratengine] 📡 order-status socket on (%s)", smartconnect.OrderStreamURL)
	svc.orderWS.setStatus(orderWSConnecting)
	go stream.Run(ctx)
}

// wireAlerts routes executor and engine alerts to operatorAlert.
func (svc *Service) wireAlerts() {
	svc.orderExecutor.SetAlerter(svc.operatorAlert)
	svc.orderExecutor.SetMarketOpen(func() bool { return markethours.IsMarketOpen(time.Now()) })
	svc.tfEngine.OnExitDropped = func(sig strategy.Signal) {
		svc.operatorAlert("DROPPED EXIT " + sig.StrategyName + " " + string(sig.Side) + " — signal channel full; position may still be open")
	}
	svc.tfEngine.OnEntryDropped = func(sig strategy.Signal) {
		svc.operatorAlert("DROPPED ENTRY " + sig.StrategyName + " " + string(sig.Side) + " — signal channel full; trade missed")
		if c := svc.entryCancellerFor(sig.StrategyName); c != nil {
			c.CancelEntry(sig.Side, "signal channel full")
		}
	}
}

// onFill records a fill in the P&L tracker and portfolio. Trades are
// booked here, from the executor's fills, not when the signal fires: an
// order that was blocked, rejected or never filled never shows as a trade,
// and a failed exit leaves the position open in P&L too. Runs on the order
// goroutine; the dashboard publish is handed off.
func (svc *Service) onFill(f orderexec.FillReport) {
	sig := f.Signal
	qty := f.Qty
	if qty <= 0 {
		qty = sig.Qty
	}
	// Single-leg fills are booked on the index instrument that opened them.
	// A leg of a basket is booked on its own option contract, so legs
	// never share a cost basis.
	token, exchange := sig.Token, sig.Exchange
	opening := f.Direction == "BUY"
	if sig.Leg != "" && sig.FNOToken != "" {
		token, exchange = sig.FNOToken, svc.cfg.FNOExchange
		if exchange == "" {
			exchange = "NFO"
		}
		opening = (f.Direction == "BUY") != sig.Short
	}
	realized := svc.pnlTracker.RecordTrade(portfolio.Trade{
		StrategyName: sig.StrategyName,
		Token:        token,
		Exchange:     exchange,
		Action:       f.Direction,
		Qty:          qty,
		Price:        f.FillPricePaise,
		Timestamp:    time.Now(),
		Short:        sig.Leg != "" && sig.Short,
	})
	if svc.portfolio != nil {
		if opening {
			openQty := qty
			if sig.Leg != "" && sig.Short {
				openQty = -qty
			}
			svc.portfolio.OpenPosition(token, exchange, openQty, f.FillPricePaise)
		} else if f.Partial {
			svc.portfolio.ReducePosition(token, exchange, qty)
		} else {
			svc.portfolio.ClosePosition(token, exchange)
		}
	}
	log.Printf("[stratengine] P&L: %s %s %s:%s leg=%q qty=%d fill=%d paise real=%v realized=%d paise",
		sig.StrategyName, f.Direction, exchange, token, sig.Leg, qty, f.FillPricePaise, f.Real, realized)
	if svc.pnlLedger != nil {
		key := sig.StrategyName + "|" + exchange + ":" + token + "|" + sig.Leg
		svc.pnlLedger.record(svc.ledgerFill(f, key, exchange, token, qty, realized, opening))
	}
	svc.tgFilled(f)

	if svc.redisWriter != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			svc.publishPnLSummary(ctx)
		}()
	}
}

// positionReconcileLoop compares the executor's real positions with the
// broker's once at startup (so a position the restored state doesn't know
// about is reported before the first signal) and then every
// positionReconcileInterval during market hours. It alerts on any
// mismatch and does not act on it.
func (svc *Service) positionReconcileLoop(ctx context.Context) {
	svc.reconcilePositionsOnce(true)
	ticker := time.NewTicker(positionReconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if !markethours.IsMarketOpen(time.Now()) {
			continue
		}
		svc.reconcilePositionsOnce(false)
	}
}

func (svc *Service) reconcilePositionsOnce(startup bool) {
	// Protective stops first: a stop that filled closes its position
	// before positions are compared, and a missing one is re-placed. Only
	// in session: the exchange refuses new stop orders when closed.
	if markethours.IsMarketOpen(time.Now()) {
		svc.orderExecutor.SweepProtection()
	}
	if err := svc.orderExecutor.RefreshMargin(); err != nil {
		log.Printf("[stratengine] ⚠️  margin refresh: %v", err)
	}
	res, err := svc.orderExecutor.ReconcileAndFix()
	if errors.Is(err, orderexec.ErrNotLive) {
		return
	}
	if err != nil {
		log.Printf("[stratengine] ⚠️  position reconcile failed: %v", err)
		return
	}
	when := ""
	if startup {
		when = " at startup"
	}
	for _, f := range res.Fixed {
		svc.operatorAlert("POSITION RECONCILED" + when + ": " + f)
	}
	for _, m := range res.Waiting {
		log.Printf("[stratengine] ⏳ position drift%s %s — fixed next pass if it persists", when, m)
	}
	for _, m := range res.Unsafe {
		svc.operatorAlert("POSITION MISMATCH" + when + " " + m.String() + " — new entries halted; check broker and close/adjust manually")
	}
	// Unsafe drift halts new entries (exits still run) until a pass is clean.
	switch halt := len(res.Unsafe) > 0; {
	case halt && !svc.reconcileHalt.Swap(true):
		log.Printf("[stratengine] 🛑 entries HALTED by position reconcile")
	case !halt && svc.reconcileHalt.Swap(false):
		svc.operatorAlert("positions match the broker again — new entries resumed")
	}
}

// isRealStrategy reports a strategy whose orders may be real: the legacy
// real-order name or one in the executor's live allowlist. Automated
// closers (exitwatch, exit policy) never act on these.
func (svc *Service) isRealStrategy(name string) bool {
	if name == model.RealOrderStrategy {
		return true
	}
	return svc.orderExecutor != nil && svc.orderExecutor.IsRealStrategy(name)
}

// attachOrderJournal opens the SQLite order journal and gives the executor
// its ledger. Without it, live mode refuses real entries (RequireJournal).
func (svc *Service) attachOrderJournal() {
	path := svc.cfg.OrderJournalPath
	if path == "" {
		log.Println("[stratengine] ⚪ order journal disabled (STRAT_ORDER_JOURNAL_PATH empty)")
		return
	}
	j, err := oms.OpenJournal(path)
	if err != nil {
		log.Printf("[stratengine] 🚨 order journal %s: %v — real entries will be refused", path, err)
		return
	}
	ledger, err := oms.NewLedger(j)
	if err != nil {
		j.Close()
		log.Printf("[stratengine] 🚨 order ledger replay %s: %v — real entries will be refused", path, err)
		return
	}
	if n := len(ledger.Working()); n > 0 {
		log.Printf("[stratengine] 📒 order journal %s: %d order(s) not terminal at startup", path, n)
	}
	svc.orderExecutor.SetOrderLedger(ledger)
}
