package stratengine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"trading-systemv1/config"
	"trading-systemv1/internal/heartbeat"
	"trading-systemv1/internal/instruments"
	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/notification"
	"trading-systemv1/internal/orderexec"
	"trading-systemv1/internal/pnlstore"
	"trading-systemv1/internal/portfolio"
	redisstore "trading-systemv1/internal/store/redis"
	"trading-systemv1/internal/strategy"
	"trading-systemv1/pkg/smartconnect"
)

// getEnvInt reads an integer from environment variable with a default fallback
func getEnvInt(key string, defaultVal int) int {
	if val := os.Getenv(key); val != "" {
		if parsed, err := strconv.Atoi(val); err == nil {
			return parsed
		}
	}
	return defaultVal
}

// Service is the top-level orchestrator for the strategy engine.
// Runs NIFTY50_SR (paper only).
type Service struct {
	cfg Config

	tfEngine *strategy.TFEngine
	extras   []*extraUnderlying // per-underlying resolver beyond NIFTY, for Telegram calls (tg_underlyings.go)
	// Telegram call strategies: TELEGRAM_SIGNAL first, then one per
	// STRAT_TG_CHANNELS chat (tgChats routes those chats).
	tgStrategies []*strategy.TelegramSignal
	tgChats      map[int64]*strategy.TelegramSignal
	tgPaused     map[int64]bool // chats paused on the dashboard: no new calls
	tgBTST       map[int64]bool // chats whose next-day/BTST calls are traded (default off)
	// tgMu guards tgStrategies, tgChats, tgPaused and tgBTST: dashboard
	// channel edits (tgChannelsLoop) change them while calls are routed.
	tgMu sync.RWMutex
	// tgArmsSaveMu orders saves of the waiting Telegram calls, so an
	// older list never overwrites a newer one.
	tgArmsSaveMu sync.Mutex
	tgRecv       tgReceipts  // call key → tgsignal receipt time (latency timeline)
	tgContracts  tgContracts // call key → armed option contract (live price on the dashboard)

	redisReader   *redisstore.Reader
	redisWriter   *redisstore.Writer
	journal       *strategy.SignalJournal
	pnlLedger     *pnlLedger      // closed-trade ledger (pnl_ledger.go); nil when off
	pnlStore      *pnlstore.Store // its SQLite store
	notifier      notification.Notifier
	orderExecutor *orderexec.OrderExecutor

	// Contract resolution (option_select.go). legResolver is a test hook;
	// legPicker is built lazily from the instrument master.
	legResolver   legResolver
	legPicker     *instruments.StrikePicker
	legPickerOnce sync.Once

	ladderState                // strike ladder + per-entry option selection (option_select.go)
	deltaState                 // entry quality guard (delta_guard.go)
	futures     futureResolver // test hook; nil = instrument master

	refused            refusedLog           // today's blocked entries (refused.go)
	refusedPublishHook func(payload string) // test hook for recordRefusedEntry

	exitPol exitPolicyState // unified exit layer (exit_policy.go)

	// Portfolio & P&L tracking
	pnlTracker *portfolio.PnLTracker
	portfolio  *portfolio.Portfolio

	// Session manager for health monitoring
	sessionManager atomic.Pointer[smartconnect.SessionManager]
	live           liveBoot                               // real-order arming (liveboot.go)
	greekSession   greekSessionState                      // greek-triggered logins (greek_session.go)
	greekLogin     func(*smartconnect.SmartConnect) error // test hook for loginInPlace
	// orderWS is the order-status socket state for the Health page.
	orderWS orderWSStats

	streams    []string
	tfCandleCh chan model.TFCandle
	tickCh     chan model.Tick // raw ticks for live stoploss checking

	// lots per trade by index from the dashboard (lots.go); nil = 1 each.
	lots atomic.Pointer[map[string]int64]
	// Dashboard kill switch (cmd:config_update); see killSwitchActive.
	uiKillSwitch atomic.Bool
	serverIP     serverIPWatch // outgoing public IP, for Angel's IP check
	// reconcileHalt blocks new entries while broker positions disagree
	// with the executor in a way it must not fix itself.
	reconcileHalt atomic.Bool

	// snapshotMu serialises saveSnapshot (periodic loop + after each order)
	// so an older snapshot can never overwrite a newer one in Redis.
	snapshotMu sync.Mutex
	// snapReq asks snapshotLoop for a full snapshot soon (coalesced);
	// executorMu serialises the small executor-only intent write.
	snapReq    chan struct{}
	executorMu sync.Mutex
	// reportCh carries signalLoop's journal and dashboard work to
	// reportLoop (see report).
	reportCh chan func()

	// Per-strategy FIFO order workers; see dispatchOrder.
	orderQueuesMu sync.Mutex
	orderQueues   map[string]chan strategy.Signal
	orderRunner   func(context.Context, strategy.Signal) // nil = executeAndPersist

	// tgStates follows each call in the shared state machine, compared
	// with the strategies only (tg_stateshadow.go).
	tgStates tgStateShadow

	// parkMu makes loading and arming the parked calls one step against a
	// caller's cancel (cancelParked).
	parkMu sync.Mutex

	// parkHook, when set (tests), captures a BTST/next-day call instead of
	// the Redis park store; nil uses Redis (model.TGNextDayKey).
	parkHook func(model.TGSignal) error

	// tgCloses, when set (tests), replaces the broker's one-minute candles
	// of the past check (tg_pastcheck.go).
	tgCloses      func(exchange, token string, now time.Time) ([]pastClose, error)
	tgOutcomeHook func(callKey, event, detail string) // tests: sees every outcome
	// candleSM reads those candles in paper mode (startCandleSession).
	candleSM   atomic.Pointer[smartconnect.SessionManager]
	candleRate candlePacer
	pastBook   pastBook // recent closes of the called contracts
	// tgPosSaveMu holds one *sync.Mutex per Telegram strategy (saveTGPosition).
	tgPosSaveMu sync.Map
	// tgExits are the Telegram exits the executor has not finished
	// (tg_pendingexit.go); tgOutcomes the outcomes on their way to Redis.
	tgExitsMu  sync.Mutex
	tgExits    map[string]tgExit
	tgOutcomes outcomeQueue
	clock      func() time.Time // tests; nil = time.Now
	// tgLateFills are calls whose entry filled after the strategy had
	// withdrawn it: their sale is reported from the fill (tgFilled).
	tgLateFills sync.Map

	liveOrdersView // dashboard pub:orders state (liveorders.go)
}

// New creates a new strategy engine Service.
func New(cfg Config) (*Service, error) {
	// Load holidays from NSE API / cache / hardcoded fallback
	configDir := markethours.GetConfigDir()
	markethours.InitHolidays(configDir)
	markethours.StartBackgroundRefresher(context.Background(), configDir)

	// ── Pre-load Instrument Master for dynamic lot sizes ──
	log.Println("[stratengine] 📥 Pre-loading instrument master for lot sizes...")
	im := instruments.GetInstrumentMaster()
	if err := im.EnsureLoaded(30 * time.Second); err != nil {
		log.Printf("[stratengine] ⚠️  Instrument master load failed — every BUY, paper and real, is refused until it loads: %v", err)
	} else {
		log.Println("[stratengine] ✅ Instrument master loaded successfully")
	}

	svc := &Service{
		cfg:            cfg,
		tfCandleCh:     make(chan model.TFCandle, 5000),
		tickCh:         make(chan model.Tick, 10000),
		snapReq:        make(chan struct{}, 1),
		reportCh:       make(chan func(), reportQueueDepth),
		liveOrdersView: liveOrdersView{liveOrders: make(map[string]*liveOrderRuntime), liveOrdersDirty: make(chan struct{}, 1)},
	}

	if err := svc.openIO(cfg); err != nil {
		return nil, err
	}

	// ── Notifier ──
	if cfg.NotifyWebhook != "" {
		svc.notifier = notification.NewWebhookNotifier(cfg.NotifyWebhook)
	} else {
		svc.notifier = notification.NewLogNotifier()
	}

	// ── Portfolio & P&L ──
	svc.portfolio = portfolio.New()
	svc.pnlTracker = portfolio.NewPnLTracker()

	svc.buildStrategies(cfg)
	svc.buildExecution(cfg)

	return svc, nil
}

// openIO opens the Redis reader and writer and the signal journal,
// closing what it opened on error.
func (svc *Service) openIO(cfg Config) error {
	// ── Redis reader (stream consumer) ──
	var err error
	svc.redisReader, err = redisstore.NewReader(redisstore.ReaderConfig{
		Addr:          cfg.RedisAddr,
		Password:      cfg.RedisPassword,
		ConsumerGroup: cfg.ConsumerGroup,
		ConsumerName:  cfg.ConsumerName,
	})
	if err != nil {
		return fmt.Errorf("redis reader: %w", err)
	}

	// ── Redis writer (for snapshot persistence) ──
	svc.redisWriter, err = redisstore.New(redisstore.WriterConfig{
		Addr:     cfg.RedisAddr,
		Password: cfg.RedisPassword,
	})
	if err != nil {
		svc.redisReader.Close()
		return fmt.Errorf("redis writer: %w", err)
	}

	// ── Signal journal (SQLite) ──
	os.MkdirAll("data", 0o755)
	svc.journal, err = strategy.NewSignalJournal(cfg.JournalPath)
	if err != nil {
		svc.redisReader.Close()
		svc.redisWriter.Close()
		return fmt.Errorf("signal journal: %w", err)
	}

	return nil
}

// buildStrategies initialises the exit policy and the TF engine. Telegram
// strategies register per channel; no static strategies are built.
func (svc *Service) buildStrategies(cfg Config) {
	svc.initExitPolicy()

	svc.tfEngine = strategy.NewTFEngine(1000)

	registered := 0
	if cfg.TGEnabled {
		// Per-underlying contract resolution for Telegram calls on indices
		// beyond NIFTY (SENSEX, BANKNIFTY), independent of any strategy.
		svc.buildTGExtras()
		for _, s := range svc.buildTGStrategies(cfg) {
			svc.wireTGStrategy(s)
			registered++
		}
	}
	if registered == 0 {
		log.Println("[stratengine] ⚪ No strategies registered — all detached from engine")
	}

}

// buildExecution creates the session manager (live orders), the order
// executor and the option pickers.
func (svc *Service) buildExecution(cfg Config) {
	// The executor starts paper. Real orders are armed from the dashboard
	// (liveboot.go: armLive logs in the Angel session and attaches it), never
	// by env: STRAT_LIVE_ORDERS and STRAT_LIVE_STRATEGIES are ignored.

	// ── Order Executor ──
	svc.orderExecutor = orderexec.NewOrderExecutor(orderexec.Config{
		LotSizeOf: func(symbol string) (int64, error) {
			return instruments.GetInstrumentMaster().GetLotSize(symbol)
		},
		CallFNOToken:         cfg.CallFNOToken,
		CallFNOSymbol:        cfg.CallFNOSymbol,
		PutFNOToken:          cfg.PutFNOToken,
		PutFNOSymbol:         cfg.PutFNOSymbol,
		FNOExchange:          cfg.FNOExchange,
		FNOOrderType:         cfg.FNOOrderType,
		FNOProductType:       cfg.FNOProductType,
		FNOStopLossPaise:     cfg.GTTStopLossPaise,
		GTTTargetBps:         cfg.GTTTargetBps,
		FreezeQty:            cfg.FreezeQty,
		MaxDayLossPaise:      cfg.LiveMaxDayLossPaise,
		MaxDayLossTotalPaise: cfg.LiveMaxDayLossTotalPaise,
		MaxOpenTrades:        cfg.MaxOpenTrades,
		MaxSameContract:      cfg.MaxSameContract,
		RequireJournal:       true,
		ProtectionMode:       cfg.ProtectionMode,
		ExitModifiesStop:     cfg.ExitModifiesStop,
		ExecMode:             cfg.ExecMode,
		ChaseTicks:           cfg.ChaseTicks,
		ChaseReprices:        cfg.ChaseReprices,
		ChaseMaxBps:          cfg.ChaseMaxBps,
		MarginBufferPct:      cfg.MarginBufferPct,
		AngelAPIKey:          cfg.AngelAPIKey,
		AngelClientID:        cfg.AngelClientID,
		AngelPassword:        cfg.AngelPassword,
		AngelTOTP:            cfg.AngelTOTP,
		LogPrefix:            "[order_executor]",

		PaperSlippageBps:      cfg.PaperSlippageBps,
		PaperSlippageMinPaise: cfg.PaperSlippageMinPaise,
	})

	// P&L source for the executor's daily max-loss gate on real entries.
	svc.orderExecutor.SetPnLTracker(svc.pnlTracker)
	svc.attachOrderJournal()
	svc.attachPNLLedger()
}

// Run starts all subsystems and blocks until ctx is cancelled.
func (svc *Service) Run(ctx context.Context) error {
	log.Println("[stratengine] starting Strategy Engine...")
	svc.live.ctx = ctx
	for _, name := range []string{"STRAT_LIVE_ORDERS", "STRAT_LIVE_STRATEGIES"} {
		if os.Getenv(name) != "" {
			log.Printf("[stratengine] ℹ️  %s is ignored: real orders are armed from the dashboard (Settings → Real orders, and each channel's Live switch)", name)
		}
	}
	for _, name := range []string{"STRAT_QTY", "NIFTY_LOT_SIZE", "SENSEX_LOT_SIZE", "BANKNIFTY_LOT_SIZE"} {
		if os.Getenv(name) != "" {
			log.Printf("[stratengine] ℹ️  %s is ignored: lot sizes come only from Angel's instrument file", name)
		}
	}

	for _, name := range []string{"STRAT_LIVE_LOTS", "STRAT_TG_LOTS", "STRAT_TG_LOTS_BY_INDEX", "STRAT_TG_DEFAULT_TARGET_LOTS"} {
		if os.Getenv(name) != "" {
			log.Printf("[stratengine] ℹ️  %s is ignored: lots per trade are set on the dashboard (Settings → Lots per trade)", name)
		}
	}
	svc.loadLots(ctx)

	svc.restoreAndWire(ctx)
	svc.armForRestoredPositions()
	if svc.cfg.TGEnabled {
		svc.loadTGChannels(ctx) // dashboard channel list over the env one
	}
	svc.restoreTGPosition(ctx)
	// A restored trade's exchange stop catches up with its strategy stop
	// (raised while the process was down or before the move was saved).
	for _, tg := range svc.tgAll() {
		svc.syncTGLevels(tg.Name())
	}
	svc.warmupRangeStrategies()
	svc.refreshVolumeToken(ctx, time.Now())
	stopMetrics := svc.startMetrics()
	defer stopMetrics()

	// ── Dashboard kill switch + broker position reconciliation ──
	go svc.configUpdateLoop(ctx)
	go svc.publishSessionHealth(ctx)
	go svc.serverIPLoop(ctx)
	go svc.ipCheckLoop(ctx)
	go svc.positionReconcileLoop(ctx)
	svc.startOrderStream(ctx)
	svc.startKeepWarm(ctx)

	// ── Re-subscribe the picker universe + strike ladder on market open
	// (mdengine (re)connect), not only at midnight ──
	go svc.marketStateLoop(ctx)

	// ── Discover streams for TF=60 (1m candles) ──
	svc.streams = svc.buildStreams(ctx)
	log.Printf("[stratengine] consuming from %d streams: %v", len(svc.streams), svc.streams)

	// ── Ensure consumer groups ──
	if len(svc.streams) > 0 {
		if err := svc.redisReader.EnsureConsumerGroup(ctx, svc.streams); err != nil {
			log.Printf("[stratengine] WARNING: consumer group setup: %v", err)
		}
	}

	// ── Recover pending messages ──
	if len(svc.streams) > 0 {
		if err := svc.redisReader.RecoverPending(ctx, svc.streams, svc.tfCandleCh); err != nil {
			log.Printf("[stratengine] pending recovery error: %v", err)
		}
	}

	// ── Start PEL reclaimer ──
	svc.startPELReclaimer(ctx)

	// ── Start heartbeat publisher ──
	go heartbeat.NewPublisher("stratengine", svc.redisWriter.Client()).Run(ctx)

	// ── Start session health publisher ──

	// ── Start consumer (Redis → tfCandleCh) ──
	svc.startConsumer(ctx)

	// ── Start TFEngine (tfCandleCh → signals) ──
	go svc.tfEngine.Run(ctx, svc.tfCandleCh)

	// ── Start tick subscriber (Redis PubSub → tickCh) ──
	go func() {
		if err := svc.redisReader.SubscribeTicks(ctx, svc.tickCh); err != nil {
			log.Printf("[stratengine] tick subscriber error: %v", err)
		}
	}()

	// ── Start tick router (tickCh → strategies for live SL + FNO LTP tracking) ──
	tfTickCh := make(chan model.Tick, 10000)
	go svc.tickRouterLoop(ctx, tfTickCh)
	go svc.liveOrdersLoop(ctx)
	go svc.tfEngine.RunTicks(ctx, tfTickCh)

	// ── Start signal processor (signals → journal + notify + orders) ──
	go svc.signalLoop(ctx)
	go svc.reportLoop(ctx)

	// ── Open-position context for exitwatch (pub:poscontext, internal) ──
	go svc.posContextLoop(ctx)

	// ── exitwatch exit requests (cmd:exitwatch:exit) for ExitWatchAuto ──
	if len(svc.cfg.ExitWatchAuto) > 0 {
		go svc.exitRequestLoop(ctx)
	}

	// ── Dashboard position commands (cmd:position): paper SL/target/exit ──
	if len(svc.tgAll()) > 0 {
		go svc.positionCommandLoop(ctx)
	}

	// ── Telegram group calls (cmd:tgsignal) for TELEGRAM_SIGNAL ──
	if len(svc.tgAll()) > 0 {
		go svc.tgChannelsLoop(ctx)
		go svc.startCandleSession(ctx)
		go svc.tgPrepareLoop(ctx)
		go svc.startTGReaders(ctx)
		go svc.tgStateLoop(ctx)
		if config.GetEnv("TG_API_ID", "") != "" && svc.redisWriter != nil {
			go svc.tgHealthLoop(ctx)
		}
	}

	// ── Unified exit layer: minute evaluation + config reload ──
	go svc.exitPolicyLoop(ctx)
	go svc.exitPolicyReloadLoop(ctx)

	// ── Dashboard option chain contract list (no subscription) ──
	go svc.optChainLoop(ctx)

	// ── Option chain warm-up: entries read the cached chain only ──
	if svc.needsEntryChain() {
		go svc.chainWarmLoop(ctx)
	}

	// ── Start snapshot loop ──
	go svc.snapshotLoop(ctx)

	// ── Stale position cleanup: exit any position from a previous day ──
	// Happens once at startup. Positions restore from snapshot but if the snapshot
	// is from yesterday they need to be force-exited so we start the day clean.
	svc.clearStalePositions()
	svc.publishLiveOrders(ctx)

	// ── EOD flatten: cut all positions at 15:29:30 IST (just before the 15:30 close) ──
	go svc.eodAutoExitLoop(ctx)

	// ── BTST / next-day calls: arm parked calls at each session open (09:15 IST) ──
	go svc.nextDayArmLoop(ctx)

	// ── Daily PnL reset at 00:00 IST so the profit cap, win/loss tallies,
	// and trade counters do not leak yesterday's values into today.
	go svc.dailyResetLoop(ctx)

	// ── Banner ──
	log.Println("[stratengine] ╔════════════════════════════════════════════════════════╗")
	log.Println("[stratengine] ║  Strategy Engine Active                               ║")
	log.Println("[stratengine] ║                                                       ║")
	log.Println("[stratengine] ║  [Redis Streams] → [TFEngine] → [Journal + Notify]    ║")
	log.Printf("[stratengine] ║  Strategies: NIFTY50, HYBRID                         ║")
	log.Printf("[stratengine] ║  Lots: %v | Snapshot: %ds | Live: %v                ║", svc.lotsPerTrade(), svc.cfg.SnapshotIntervalS, svc.liveOn())
	if svc.cfg.KillSwitch {
		log.Println("[stratengine] ║  ⚠️  KILL SWITCH ACTIVE — entries blocked             ║")
	}
	log.Println("[stratengine] ╚════════════════════════════════════════════════════════╝")
	log.Println("[stratengine] ✅ all systems running.")

	// Block until context cancelled
	<-ctx.Done()

	// ── Graceful shutdown ──
	svc.shutdown()
	return nil
}

// tickRouterLoop reads raw ticks and fans them out to:
// 1. tfTickCh — for strategy index SL checks (RunTicks)
// 2. orderExecutor.UpdateLTP — for FNO price tracking
func (svc *Service) tickRouterLoop(ctx context.Context, tfTickCh chan<- model.Tick) {
	for {
		select {
		case <-ctx.Done():
			return
		case tick, ok := <-svc.tickCh:
			if !ok {
				return
			}
			// Memory only from here on: a stop must never wait for Redis.
			svc.orderExecutor.UpdateLTP(tick)
			// Strategies first: they check the held trades' stops.
			select {
			case tfTickCh <- tick:
			default:
				// drop if channel full
			}
			svc.exitPolicyTick(tick)
			svc.pastBook.tick(pastKey(tick.Exchange, tick.Token), tick.Price, tick.CanonicalTS())
			svc.updateLiveOrdersFromTick(tick)
		}
	}
}

// sessionHealthPayload is what the Session health page shows for stratengine:
// the order session's metrics once real orders are armed, else a neutral
// "paper" status (no broker session is a valid state, not a fault).
func (svc *Service) sessionHealthPayload() map[string]interface{} {
	sm := svc.sessionManager.Load()
	if sm == nil {
		return map[string]interface{}{
			"service":      "stratengine",
			"purpose":      "Order Execution",
			"status":       "paper",
			"message":      "Paper mode: no broker session (turn on Settings → Real orders to start one)",
			"last_updated": time.Now().UTC().Format(time.RFC3339),
		}
	}
	sessionInfo := sm.GetSessionInfo()
	return map[string]interface{}{
		"service":              "stratengine",
		"purpose":              "Order Execution",
		"healthy":              sm.IsHealthy(),
		"valid":                sessionInfo["valid"],
		"age_minutes":          sessionInfo["age_minutes"],
		"time_until_refresh":   sessionInfo["time_until_refresh"],
		"circuit_breaker_open": sessionInfo["circuit_breaker_open"],
		"total_refreshes":      sessionInfo["total_refreshes"],
		"successful_refreshes": sessionInfo["successful_refreshes"],
		"failed_refreshes":     sessionInfo["failed_refreshes"],
		"last_refresh":         sessionInfo["last_refresh"],
		"last_error":           sessionInfo["last_error"],
		"last_error_kind":      sessionInfo["last_error_kind"],
		"failing_since":        sessionInfo["failing_since"],
		"last_updated":         time.Now().UTC().Format(time.RFC3339),
	}
}

// publishSessionHealth publishes session health to Redis every 30 seconds
// This allows the API Gateway to monitor StratEngine's session status
func (svc *Service) publishSessionHealth(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	publish := func() {
		data, err := json.Marshal(svc.sessionHealthPayload())
		if err != nil {
			log.Printf("[stratengine] ⚠️  failed to marshal session health: %v", err)
			return
		}

		// Publish to Redis with 2-minute TTL (in case stratengine crashes)
		if err := svc.redisWriter.Client().Set(ctx, "session:stratengine:health", string(data), 2*time.Minute).Err(); err != nil {
			log.Printf("[stratengine] ⚠️  failed to publish session health: %v", err)
		}
	}

	// Publish immediately on start
	publish()

	// Then publish every 30 seconds
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			publish()
		}
	}
}
