// Package orderexec provides a shared FNO order executor used by both
// stratengine and stratengine_ind services.
//
// It tracks live LTP for CALL/PUT FNO tokens from tick data,
// and places buy/sell orders when strategy signals fire.
//
// Mutual exclusion: only one of CALL or PUT can be active at a time.
// Buying CALL blocks PUT entries. Selling CALL unblocks PUT entries.
//
// Safety features:
//   - Circuit breaker: trips after 3 consecutive broker failures, reopens after 30s
//   - Rate limiter: max 10 orders per 60s window
//   - Idempotency keys: logged for audit trail
package orderexec

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"trading-systemv1/internal/circuitbreaker"
	"trading-systemv1/internal/metrics"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/oms"
	"trading-systemv1/pkg/smartconnect"

	"github.com/pquerna/otp/totp"
)

// Config holds FNO order execution configuration.
// Extracted from the per-service Config to avoid duplication.
type Config struct {
	LiveOrders bool // true = place real orders, false = dry-run (log only)

	// LotSizeOf returns a contract's exchange lot size (the instrument
	// master). Nil refuses every entry, paper and real: its size is unknown.
	LotSizeOf func(symbol string) (int64, error)

	// LiveStrategies names the strategies allowed to send real orders.
	// A real order still needs LiveOrders and a live session as well.
	LiveStrategies []string

	// Entry size, paper and real: LiveLots (default 1) lots of the
	// contract's exchange lot size (from the instrument master), or the
	// lots SetLots gave its index. A real entry whose lot size is unknown, or
	// whose quantity exceeds FreezeQty, is refused — never guessed.
	LiveLots  int64
	FreezeQty int64 // exchange freeze quantity in units (default 1800)

	// MaxDayLossPaise blocks new real entries once a strategy's daily P&L
	// is at or below -MaxDayLossPaise. Exits are never blocked. 0 = off.
	MaxDayLossPaise int64
	// MaxDayLossTotalPaise blocks new real entries once the summed daily
	// P&L of all live strategies (one shared broker account) is at or
	// below -MaxDayLossTotalPaise. 0 = off.
	MaxDayLossTotalPaise int64

	// MaxOpenTrades refuses a BUY while this many trades are open over all
	// strategies; MaxSameContract while this many hold the same contract.
	// Paper and real count apart. Exits are never blocked. 0 = off.
	MaxOpenTrades   int64
	MaxSameContract int64

	// RequireJournal refuses real entries while no order ledger is set
	// (SetOrderLedger), so no real order is sent without a durable record.
	RequireJournal bool

	CallFNOToken   string // Angel One symbol token for CALL option
	CallFNOSymbol  string // trading symbol for CALL option
	PutFNOToken    string // Angel One symbol token for PUT option
	PutFNOSymbol   string // trading symbol for PUT option
	FNOExchange    string // exchange (e.g. "NFO")
	FNOOrderType   string // "MARKET" or "LIMIT"
	FNOProductType string // "CARRYFORWARD" or "INTRADAY"

	// FNOStopLossPaise: fixed stop loss distance below FNO entry premium,
	// in paise. 1000 = ₹10 below buy price. Placed at the exchange via a
	// GTT rule. 0 disables the SL GTT.
	FNOStopLossPaise int64
	// GTTTargetBps places a target GTT this many basis points above the
	// entry price (150 = +1.5%). 0 = no target GTT (the default): the two
	// GTT rules are not one-cancels-other, so once either fires the other
	// stays live and can sell short on a flat position.
	GTTTargetBps int64
	// ProtectionMode picks how a filled real entry is protected at the
	// exchange: ProtectionStop ("sl", one resting stop order) or
	// ProtectionGTT ("gtt"). Empty means "gtt".
	ProtectionMode string
	// ExitModifiesStop: a real exit in stop mode first modifies the
	// resting stop into a marketable LIMIT (one call, the same order, so
	// nothing can sell twice); a refused modify falls back to cancel,
	// confirm, then sell.
	ExitModifiesStop bool

	// ExecMode picks how real orders are priced: ExecChase ("chase") or
	// ExecMarket ("market", FNOOrderType as is). Empty means "market".
	ExecMode      string
	ChaseTicks    int64 // ticks through the touch for a marketable LIMIT (default 2)
	ChaseReprices int   // re-prices before a BUY is cancelled / a SELL goes MARKET
	ChaseMaxBps   int64 // a BUY is never chased more than this above its first price; 0 = no cap

	// MarginBufferPct: a real BUY needs cached available margin ≥ price ×
	// qty × (100+pct)/100 (see RefreshMargin). Negative turns the check off.
	MarginBufferPct int64

	FNOTickPaise  int64 // exchange tick size for GTT prices (default 5 paise)
	AngelAPIKey   string
	AngelClientID string
	AngelPassword string
	AngelTOTP     string
	LogPrefix     string // log prefix, e.g. "[order_executor]" or "[order_executor_ind]"

	// Paper fills cross the spread like a real order would: a paper BUY
	// fills at LTP + slip, a SELL at LTP − slip, slip = max(LTP×bps/10000,
	// min). Zero = fill at LTP. Real orders are never touched.
	PaperSlippageBps      int64
	PaperSlippageMinPaise int64

	// Circuit breaker config (optional — defaults used if zero)
	CBMaxFailures  int           // consecutive failures before circuit opens (default: 3)
	CBResetTimeout time.Duration // time to wait before half-open probe (default: 30s)

	// Rate limiter config (optional — defaults used if zero)
	RLMaxOrders int           // max orders per window (default: 10)
	RLWindow    time.Duration // rate limit window (default: 60s)

	// Session manager (optional — if provided, uses session manager instead of creating new session)
	SessionManager *smartconnect.SessionManager
}

// OrderExecutor handles FNO order placement via SmartConnect.
type OrderExecutor struct {
	cfg Config
	sc  *smartconnect.SmartConnect
	api broker // what orders go through; the same client as sc in production

	// keyLocks serialises orders per position key; see keyLock.
	keyLocks sync.Map

	// pushes holds terminal statuses from the order-status socket.
	pushes pushBook

	// acks holds the last real orders' send→ack times for the dashboard.
	acks ackRing

	// Rate-limited order-book reader, created on first use.
	bookOnce sync.Once
	books    *bookReader

	// Optional operator alert sink; set via SetAlerter.
	alerter func(msg string)

	// Optional background-state-change hook; set via SetStateListener.
	onState func()

	// Optional synchronous persister run before a real order is sent; set
	// via SetIntentPersister.
	persistIntent func() error

	// exitRetries is the state of a failed real exit being sent again, per
	// position key (exit_retry.go).
	exitRetries map[string]*exitRetry
	// marketOpen, when set, ends exit retries at the close.
	marketOpen func() bool
	// restored: real positions of a restored snapshot whose first new SELL
	// still has to be checked at the broker (restored_exit.go).
	restored map[string]bool
	cb       *circuitbreaker.CircuitBreaker
	rl       *RateLimiter

	// Optional Prometheus metrics sink; set via AttachMetrics.
	prom *metrics.Metrics

	// Optional dynamic strike picker; set via SetStrikePicker.
	picker atomic.Pointer[contractRef] // swapped by stratengine's ATM goroutine

	// Optional PnL tracker for profit cap checking; set via SetPnLTracker.
	pnlTracker PnLTracker

	// Optional fill listener; set via SetFillListener.
	onFill func(FillReport)
	// onEntryDrop hears a resting entry that ended unfilled.
	onEntryDrop func(sig model.Signal, reason string)

	// Optional quote source for paper fills; set via SetQuoteSource.
	quotes QuoteSource

	// Optional durable order ledger; set via SetOrderLedger.
	ledger OrderLedger

	margin marginCache // see RefreshMargin

	// Reconcile drift seen on the previous pass, per token (see
	// ReconcileAndFix): a fix needs the same reading twice in a row.
	driftSeen map[string]int64

	// lotSizeOf returns the exchange lot size of a contract symbol.
	lotSizeOf func(symbol string) (int64, error)

	liveStrategies map[string]bool

	// dashLive holds the channel strategies the dashboard switched live
	// (SetLiveChannels), beside the env allowlist above. Own lock, so the
	// routing check never waits on oe.mu.
	liveMu   sync.RWMutex
	dashLive map[string]bool
	// lots per trade by index, from the dashboard (SetLots).
	lots atomic.Pointer[map[string]int64]

	// liveSM is the Angel session manager attached by ArmLive (guarded by mu);
	// RefreshSession delegates to it.
	liveSM *smartconnect.SessionManager

	// realEntriesOff is the dashboard's master "Real orders" switch turned
	// off: new BUYs go the paper way, exits of real positions are untouched.
	realEntriesOff atomic.Bool

	mu  sync.RWMutex
	ltp map[string]int64 // token → latest price (paise)
	// watch: real positions whose exchange stop switches to a target
	// LIMIT near the target (position key → watch), guarded by mu. See
	// levels.go.
	watch        map[string]*levelWatch // by position key
	positionInst map[string]fnoInstrument
	entryOrders  map[string]OrderRecord // position key → entry order details (value type; mutations write the whole record back under mu)
	inflight     map[string]inflightBuy // BUYs between the position gate and a stored entry
	// blockedAlerted: position key → the entry order a BUY was last
	// refused for ("already open"), so a stuck position alerts once.
	blockedAlerted map[string]string

	live      bool // true = real orders, false = dry-run log
	sessionOK bool

	// stopCh closes on Shutdown: background retries and order follows
	// end, so no order is sent after the final snapshot is written.
	stopCh   chan struct{}
	stopOnce sync.Once
}

// Shutdown stops the executor's background work (exit retries, order
// follows) before the process exits. Orders already at the broker stay
// there; the next process restores and reconciles them.
func (oe *OrderExecutor) Shutdown() {
	oe.stopOnce.Do(func() {
		if oe.stopCh != nil {
			close(oe.stopCh)
		}
	})
}

// stopping reports whether Shutdown was called.
func (oe *OrderExecutor) stopping() bool {
	select {
	case <-oe.stopCh:
		return true
	default:
		return false
	}
}

// FillReport is a completed fill: broker-confirmed for a real order,
// simulated at LTP for a paper one. P&L is recorded from these, not from
// signals, so an order that never filled never shows as a trade.
type FillReport struct {
	Signal         model.Signal
	Direction      string // BUY or SELL
	FillPricePaise int64
	Qty            int64 // filled quantity
	Real           bool  // true when the fill happened at the broker
	// Partial: a SELL of part of the position (Signal.ExitLots); the rest
	// stays open.
	Partial bool
}

// SetFillListener registers fn to be called for every fill, real or paper.
// fn runs on the order goroutine, often while ExecuteSignal holds the
// position's key lock: it must not block, and must not call an executor
// method that takes that lock (LowerStopAfterFill, MoveStop, SetTarget…)
// except from a new goroutine. Doing so hangs the strategy's order worker.
func (oe *OrderExecutor) SetFillListener(fn func(FillReport)) {
	oe.mu.Lock()
	oe.onFill = fn
	oe.mu.Unlock()
}

// PnLTracker interface for profit cap checking
type PnLTracker interface {
	GetStrategyDailyPnL(strategyName string) int64
}

type fnoInstrument struct {
	Token  string
	Symbol string
}

// OrderRecord tracks order details for BUY/SELL pairing
type OrderRecord struct {
	OrderID       string    // Broker order ID
	ClientOrderID string    // Our idempotency key
	Symbol        string    // Trading symbol
	Token         string    // Exchange token
	Side          string    // BUY or SELL
	Quantity      int64     // Order quantity
	LotSize       int64     `json:",omitempty"` // paper: the contract's lot size at the BUY, for exits in lots
	Price         int64     // Order price (paise)
	Timestamp     time.Time // Order placement time
	StrategyName  string    // Strategy that placed the order
	PositionSide  string    // CALL or PUT
	IndexToken    string    // token of the signal that opened the position (P&L key)
	IndexExchange string    // exchange of that signal
	GttRuleID     string    // Angel One GTT rule ID for 1.5% target (empty if none)
	GttSLRuleID   string    // Angel One GTT rule ID for fixed stop loss (empty if none)
	SLOrderID     string    `json:",omitempty"` // resting protective stop order (ProtectionStop)
	SLPlacedAt    time.Time `json:",omitempty"` // when SLOrderID was placed (DAY order: gone next session)
	Real          bool      // true when the order went to the broker (not paper/dry-run)
	Pending       bool      // real BUY whose outcome is not yet known; being settled in background
	ExitOrderID   string    // real SELL sent but not yet confirmed filled
	ExitRequested bool      // exit asked for while the BUY was Pending; sent once it settles
	// Resting: a Pending BUY resting at the exchange at a capped LIMIT (or
	// STOPLOSS_LIMIT, Variety STOPLOSS) until it fills, an exit cancels it
	// or RestUntil passes.
	Resting   bool      `json:",omitempty"`
	Variety   string    `json:",omitempty"`
	RestUntil time.Time `json:",omitempty"`
	// StopPaise / TargetPaise: the levels the exchange order rests at
	// (Telegram trades; 0 = the configured stop distance, no target).
	// TargetMode: the stop order was changed into a LIMIT SELL at the
	// target because the price came near it (levels.go).
	StopPaise   int64 `json:",omitempty"`
	TargetPaise int64 `json:",omitempty"`
	TargetMode  bool  `json:",omitempty"`
	// StopLowered: the stop was moved down once after an entry filled
	// below the call's entry (LowerStopAfterFill); never again.
	StopLowered bool   `json:",omitempty"`
	Leg         string `json:",omitempty"` // multi-leg id (paper legs only); "" for single-leg positions
	Short       bool   `json:",omitempty"` // leg was sold to open
}

// NewOrderExecutor creates a new order executor.
// If live=true, it initialises a SmartConnect session.
func NewOrderExecutor(cfg Config) *OrderExecutor {
	// Apply defaults for circuit breaker config
	cbMaxFailures := cfg.CBMaxFailures
	if cbMaxFailures <= 0 {
		cbMaxFailures = 3
	}
	cbTimeout := cfg.CBResetTimeout
	if cbTimeout <= 0 {
		cbTimeout = 30 * time.Second
	}

	// Apply defaults for rate limiter config
	rlMaxOrders := cfg.RLMaxOrders
	if rlMaxOrders <= 0 {
		rlMaxOrders = 10
	}
	rlWindow := cfg.RLWindow
	if rlWindow <= 0 {
		rlWindow = 60 * time.Second
	}

	// Persist resolved defaults back into cfg so log lines and gauges report
	// the values the runtime actually uses, not the zero from input cfg.
	if cfg.FreezeQty <= 0 {
		cfg.FreezeQty = 1800
	}
	if cfg.LiveLots <= 0 {
		cfg.LiveLots = 1
	}
	liveStrategies := make(map[string]bool, len(cfg.LiveStrategies))
	for _, name := range cfg.LiveStrategies {
		if name = strings.TrimSpace(name); name != "" {
			liveStrategies[name] = true
		}
	}

	cfg.CBMaxFailures = cbMaxFailures
	cfg.CBResetTimeout = cbTimeout
	cfg.RLMaxOrders = rlMaxOrders
	cfg.RLWindow = rlWindow

	oe := &OrderExecutor{
		cfg:            cfg,
		ltp:            make(map[string]int64),
		watch:          make(map[string]*levelWatch),
		stopCh:         make(chan struct{}),
		inflight:       make(map[string]inflightBuy),
		positionInst:   make(map[string]fnoInstrument),
		entryOrders:    make(map[string]OrderRecord),
		exitRetries:    make(map[string]*exitRetry),
		live:           cfg.LiveOrders,
		cb:             circuitbreaker.NewCircuitBreaker(cbMaxFailures, cbTimeout),
		rl:             NewRateLimiter(rlMaxOrders, rlWindow),
		lotSizeOf:      cfg.LotSizeOf,
		liveStrategies: liveStrategies,
	}

	if oe.lotSizeOf == nil {
		oe.lotSizeOf = noLotSize
	}

	prefix := cfg.LogPrefix
	if prefix == "" {
		prefix = "[order_executor]"
	}

	// Log circuit breaker state transitions
	oe.cb.OnStateChange = func(from, to circuitbreaker.State) {
		log.Printf("%s 🔌 Circuit breaker: %s → %s", prefix, from, to)
		// Runs under the breaker's lock: set the gauge from `to` directly.
		if oe.prom != nil {
			oe.prom.OrderCBState.Set(float64(to))
		}
	}

	log.Printf("%s ⚡ Circuit breaker: max_failures=%d reset_timeout=%v", prefix, cbMaxFailures, cbTimeout)
	log.Printf("%s ⚡ Rate limiter: max_orders=%d window=%v", prefix, rlMaxOrders, rlWindow)
	log.Printf("%s ⚡ Live strategies=%v lots=%d freeze_qty=%d max_day_loss=%d paise",
		prefix, cfg.LiveStrategies, cfg.LiveLots, cfg.FreezeQty, cfg.MaxDayLossPaise)

	if cfg.LiveOrders {
		// Use session manager if provided (recommended for production)
		if cfg.SessionManager != nil {
			oe.sc = cfg.SessionManager.GetClient()
			if oe.sc != nil {
				oe.api = oe.sc
			}
			oe.sessionOK = oe.sc != nil
			log.Printf("%s ✅ Using session manager for order execution (auto-refresh enabled)", prefix)
			log.Printf("%s 🔴 LIVE ORDER MODE (real money)", prefix)
			return oe
		}

		// Fallback: create own session (will expire without auto-refresh)
		if cfg.AngelAPIKey == "" || cfg.AngelClientID == "" {
			log.Printf("%s ⚠️  LIVE_ORDERS=true but Angel credentials missing — falling back to dry-run", prefix)
			oe.live = false
			return oe
		}

		log.Printf("%s ⚠️  WARNING: Creating session without session manager - will expire after 90 minutes!", prefix)
		sc := smartconnect.NewSmartConnect(smartconnect.Config{
			APIKey: cfg.AngelAPIKey,
		})

		// Generate TOTP
		totpCode, err := totp.GenerateCode(cfg.AngelTOTP, time.Now())
		if err != nil {
			log.Printf("%s ⚠️  TOTP generation failed: %v — falling back to dry-run", prefix, err)
			oe.live = false
			return oe
		}

		// Login
		_, err = sc.GenerateSession(cfg.AngelClientID, cfg.AngelPassword, totpCode)
		if err != nil {
			log.Printf("%s ⚠️  SmartConnect login failed: %v — falling back to dry-run", prefix, err)
			oe.live = false
			return oe
		}

		oe.sc = sc
		oe.api = sc
		oe.sessionOK = true

		log.Printf("%s ✅ SmartConnect session established — LIVE ORDER MODE", prefix)
	} else {
		log.Printf("%s 📋 Dry-run mode — orders will be logged but NOT placed", prefix)
	}

	return oe
}

// UpdateLTP updates the latest traded price for a token from tick data.
func (oe *OrderExecutor) UpdateLTP(tick model.Tick) {
	oe.mu.Lock()
	oe.ltp[tick.Token] = tick.Price
	// Few real positions: a scan is cheaper than a second index.
	type switchTo struct {
		posKey   string
		toTarget bool
	}
	var due []switchTo
	for _, w := range oe.watch {
		if w.token != tick.Token {
			continue
		}
		if toTarget, ok := w.due(tick.Price, time.Now()); ok {
			due = append(due, switchTo{w.posKey, toTarget})
		}
	}
	oe.mu.Unlock()
	for _, d := range due {
		go oe.switchTarget(d.posKey, d.toTarget)
	}
}

// GetLTP returns the current LTP for a token (0 if unknown).
func (oe *OrderExecutor) GetLTP(token string) int64 {
	oe.mu.RLock()
	defer oe.mu.RUnlock()
	return oe.ltp[token]
}

// RefreshSession re-authenticates with SmartConnect.
// Call this when an order fails due to an expired session.
func (oe *OrderExecutor) RefreshSession() error {
	prefix := oe.logPrefix()

	oe.mu.RLock()
	sm := oe.liveSM
	if sm == nil {
		sm = oe.cfg.SessionManager
	}
	oe.mu.RUnlock()
	if sm != nil {
		log.Printf("%s 🔄 delegating session refresh to SessionManager...", prefix)
		return sm.RefreshSession()
	}

	if oe.cfg.AngelAPIKey == "" || oe.cfg.AngelClientID == "" {
		return fmt.Errorf("missing Angel credentials")
	}

	sc := smartconnect.NewSmartConnect(smartconnect.Config{
		APIKey: oe.cfg.AngelAPIKey,
	})

	totpCode, err := totp.GenerateCode(oe.cfg.AngelTOTP, time.Now())
	if err != nil {
		return fmt.Errorf("TOTP generation: %w", err)
	}

	_, err = sc.GenerateSession(oe.cfg.AngelClientID, oe.cfg.AngelPassword, totpCode)
	if err != nil {
		return fmt.Errorf("SmartConnect login: %w", err)
	}

	oe.mu.Lock()
	oe.sc = sc
	oe.api = sc
	oe.sessionOK = true
	oe.mu.Unlock()

	log.Printf("%s 🔄 SmartConnect session refreshed successfully (standalone)", prefix)
	return nil
}

func (oe *OrderExecutor) logPrefix() string {
	if oe.cfg.LogPrefix != "" {
		return oe.cfg.LogPrefix
	}
	return "[order_executor]"
}

// SetStrikePicker attaches a dynamic strike picker.
// When set, ExecuteSignal uses the picker's resolved tokens instead of
// the static config tokens. If the picker is nil or not yet resolved,
// static config tokens are used as fallback.
func (oe *OrderExecutor) SetStrikePicker(picker ContractSource) {
	oe.picker.Store(&contractRef{picker})
	log.Printf("%s 🎯 dynamic strike picker attached", oe.logPrefix())
}

// SetPnLTracker attaches the P&L source for the daily max-loss gate on
// real entries (Config.MaxDayLossPaise).
func (oe *OrderExecutor) SetPnLTracker(tracker PnLTracker) {
	oe.mu.Lock()
	oe.pnlTracker = tracker
	oe.mu.Unlock()
	log.Printf("%s 💰 P&L tracker attached for daily max-loss gate", oe.logPrefix())
}

// IsRealStrategy reports whether a strategy is in the live allowlist. It
// does not say a real order will be sent: that also needs LiveOrders and a
// live session.
func (oe *OrderExecutor) IsRealStrategy(name string) bool {
	if oe.liveStrategies[name] {
		return true
	}
	oe.liveMu.RLock()
	on := oe.dashLive[name]
	oe.liveMu.RUnlock()
	// A dashboard switch-off never strands an open real trade: while the
	// strategy still holds a real entry its exits keep going to the broker.
	return on || oe.holdsRealEntry(name)
}

// ArmLive attaches a logged-in Angel session and makes the executor live:
// from then on an allowlisted (dashboard-Live) strategy's orders go to the
// broker. Call SetRealEntriesOff(true) first to keep new BUYs paper until
// the dashboard says otherwise.
func (oe *OrderExecutor) ArmLive(sm *smartconnect.SessionManager) error {
	if sm == nil {
		return errNoSession
	}
	c := sm.GetClient()
	if c == nil {
		return errNoSession
	}
	oe.mu.Lock()
	oe.sc, oe.api, oe.sessionOK, oe.live, oe.liveSM = c, c, true, true, sm
	oe.mu.Unlock()
	log.Printf("%s 🔴 LIVE ORDER MODE armed from the dashboard (real money, per-channel Live switches decide who trades)", oe.logPrefix())
	return nil
}

// HasRealEntries reports whether any real entry is tracked (open, pending
// or resting at the broker): such a position needs the broker session for
// its exits even when real orders are switched off.
func (oe *OrderExecutor) HasRealEntries() bool {
	oe.mu.RLock()
	defer oe.mu.RUnlock()
	for _, r := range oe.entryOrders {
		if r.Real {
			return true
		}
	}
	return false
}

// SetRealEntriesOff switches the dashboard's master "Real orders" switch:
// true = new BUYs are paper only. It never touches exits or open real trades.
// It reports whether the state changed.
func (oe *OrderExecutor) SetRealEntriesOff(off bool) bool {
	return oe.realEntriesOff.Swap(off) != off
}

// RealEntriesOff reports the dashboard switch (true = new BUYs are paper).
func (oe *OrderExecutor) RealEntriesOff() bool { return oe.realEntriesOff.Load() }

// SetLiveChannels replaces the set of strategies the dashboard switched
// live. It returns the names that were added and removed.
func (oe *OrderExecutor) SetLiveChannels(names []string) (added, removed []string) {
	next := make(map[string]bool, len(names))
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			next[n] = true
		}
	}
	oe.liveMu.Lock()
	for n := range next {
		if !oe.dashLive[n] {
			added = append(added, n)
		}
	}
	for n := range oe.dashLive {
		if !next[n] {
			removed = append(removed, n)
		}
	}
	oe.dashLive = next
	oe.liveMu.Unlock()
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

// holdsRealEntry reports whether strategy name has a tracked real entry
// (open, pending or resting at the broker).
func (oe *OrderExecutor) holdsRealEntry(name string) bool {
	prefix := name + "|"
	oe.mu.RLock()
	defer oe.mu.RUnlock()
	for k, r := range oe.entryOrders {
		if r.Real && strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}

// realEntryQty is the quantity of a real entry: its index's lots of the
// contract's lot size. It refuses rather than guesses: NFO rejects a
// quantity that is not a whole number of lots, and one above the freeze
// quantity would need slicing.
func (oe *OrderExecutor) realEntryQty(symbol string) (int64, error) {
	lot, err := oe.contractLot(symbol)
	if err != nil {
		return 0, err
	}
	lots := oe.lotsFor(symbol)
	qty := lots * lot
	if freeze := oe.freezeQtyFor(symbol); qty > freeze {
		return 0, fmt.Errorf("qty %d (%d lots × %d) exceeds freeze qty %d", qty, lots, lot, freeze)
	}
	return qty, nil
}

// dayLossBlocked reports whether new real entries for a strategy are
// blocked by the daily max-loss limits: the strategy's own P&L, or the sum
// over all live strategies. pnl is the value that hit the limit.
func (oe *OrderExecutor) dayLossBlocked(strategyName string) (int64, bool) {
	oe.mu.RLock()
	tracker := oe.pnlTracker
	oe.mu.RUnlock()
	if tracker == nil {
		return 0, false
	}
	if oe.cfg.MaxDayLossPaise > 0 {
		if pnl := tracker.GetStrategyDailyPnL(strategyName); pnl <= -oe.cfg.MaxDayLossPaise {
			return pnl, true
		}
	}
	if oe.cfg.MaxDayLossTotalPaise > 0 {
		var total int64
		for name := range oe.liveStrategies {
			total += tracker.GetStrategyDailyPnL(name)
		}
		oe.liveMu.RLock()
		for name := range oe.dashLive {
			if !oe.liveStrategies[name] {
				total += tracker.GetStrategyDailyPnL(name)
			}
		}
		oe.liveMu.RUnlock()
		if total <= -oe.cfg.MaxDayLossTotalPaise {
			return total, true
		}
	}
	return 0, false
}

// GetSmartConnect returns the internal SmartConnect client (e.g. for
// passing to a StrikePicker). Returns nil if not authenticated.
func (oe *OrderExecutor) GetSmartConnect() *smartconnect.SmartConnect {
	return oe.sc
}

// AttachMetrics wires the executor to a Prometheus metrics sink.
// Call this once after creating the executor.
func (oe *OrderExecutor) AttachMetrics(prom *metrics.Metrics) {
	if prom == nil {
		return
	}
	oe.prom = prom
	// Initialise the max gauge once so the dashboard always shows it.
	prom.OrderRLMax.Set(float64(oe.cfg.RLMaxOrders))
}

// reportMetrics pushes the current CB state, CB failures, and RL count
// to Prometheus. Safe to call from any goroutine.
// ReportMetrics pushes breaker and limiter state to Prometheus; call it on
// a ticker so the gauges don't go stale between orders.
func (oe *OrderExecutor) ReportMetrics() { oe.reportMetrics() }

func (oe *OrderExecutor) reportMetrics() {
	if oe.prom == nil {
		return
	}
	oe.prom.OrderCBState.Set(float64(oe.cb.CurrentState()))
	oe.prom.OrderCBFailures.Set(float64(oe.cb.Failures()))
	oe.prom.OrderRLCount.Set(float64(oe.rl.Count()))
}

// refuseEntry tells the strategy a BUY was refused before anything was
// bought, so it forgets the trade instead of following a position that
// does not exist (its exit would then book nothing).
func (oe *OrderExecutor) refuseEntry(sig model.Signal, why string) {
	oe.notifyEntryDropped(sig, "entry refused: "+why)
}

// alertBlocked raises one alert per stuck entry when a BUY is refused
// because the executor already holds (or is entering) its position.
func (oe *OrderExecutor) alertBlocked(posKey string, entry OrderRecord, hasEntry bool, sig model.Signal) {
	id := "inst"
	if hasEntry {
		// Paper ids are millisecond stamps; the entry time tells two apart.
		id = entry.OrderID + "@" + entry.Timestamp.Format(time.RFC3339Nano)
	}
	oe.mu.Lock()
	if oe.blockedAlerted == nil {
		oe.blockedAlerted = make(map[string]string)
	}
	seen := oe.blockedAlerted[posKey] == id
	oe.blockedAlerted[posKey] = id
	oe.mu.Unlock()
	if seen {
		return
	}
	held := "an entry instrument with no entry"
	if hasEntry {
		held = fmt.Sprintf("%s order %s since %s", entry.Symbol, entry.OrderID, entry.Timestamp.Format("02 Jan 15:04"))
		if entry.Pending {
			held += " (pending)"
		}
	}
	oe.alertf("BUY %s %s refused: executor already holds %s — %s. If that position is stale, exit it from the dashboard",
		sig.StrategyName, sig.Side, posKey, held)
}

func (oe *OrderExecutor) positionKey(sig model.Signal) string {
	if sig.Leg != "" {
		return sig.StrategyName + "|" + string(sig.Side) + "|" + sig.Leg
	}
	return sig.StrategyName + "|" + string(sig.Side)
}

func (oe *OrderExecutor) getPositionInstrument(sig model.Signal) (fnoInstrument, bool) {
	key := oe.positionKey(sig)
	oe.mu.RLock()
	inst, ok := oe.positionInst[key]
	oe.mu.RUnlock()
	return inst, ok
}

func (oe *OrderExecutor) setPositionInstrument(sig model.Signal, token, symbol string) {
	key := oe.positionKey(sig)
	oe.mu.Lock()
	oe.positionInst[key] = fnoInstrument{Token: token, Symbol: symbol}
	oe.mu.Unlock()
}

func (oe *OrderExecutor) clearPositionInstrument(sig model.Signal) {
	key := oe.positionKey(sig)
	oe.mu.Lock()
	delete(oe.positionInst, key)
	oe.mu.Unlock()
}

func (oe *OrderExecutor) resolveInstrument(sig model.Signal, direction string) (string, string, error) {
	prefix := oe.logPrefix()
	isCall := sig.Side == model.SideCall
	isPut := sig.Side == model.SidePut

	if !isCall && !isPut {
		return "", "", fmt.Errorf("%s signal side %q — cannot determine CALL/PUT side", prefix, sig.Side)
	}

	// Exits must use the exact instrument used at entry, even if dynamic strikes
	// have shifted or picker/static fallback changed later.
	if direction == "SELL" {
		if inst, ok := oe.getPositionInstrument(sig); ok {
			return inst.Token, inst.Symbol, nil
		}
		log.Printf("%s ⚠️  no locked entry instrument for %s %s:%s — falling back to current side mapping",
			prefix, direction, sig.StrategyName, sig.Side)
	}

	// An entry that names its own contract (range strategies pick the strike
	// from the signal close) buys exactly that one.
	if direction == "BUY" && sig.FNOToken != "" {
		return sig.FNOToken, sig.FNOSymbol, nil
	}

	if ref := oe.picker.Load(); ref != nil && ref.src != nil && ref.src.Resolved() {
		if isCall {
			token, symbol := ref.src.CallContract()
			return token, symbol, nil
		}
		token, symbol := ref.src.PutContract()
		return token, symbol, nil
	}

	// No resolved strike: use the static tokens, if any are configured.
	token, symbol := oe.cfg.PutFNOToken, oe.cfg.PutFNOSymbol
	if isCall {
		token, symbol = oe.cfg.CallFNOToken, oe.cfg.CallFNOSymbol
	}
	if token == "" {
		if direction == "SELL" {
			return "", "", fmt.Errorf("%s 🚫 no strike resolved and no entry instrument for %s %s:%s — exit has nothing to close",
				prefix, direction, sig.StrategyName, sig.Side)
		}
		return "", "", fmt.Errorf("%s 🚫 no strike resolved yet — entry skipped for %s:%s",
			prefix, sig.StrategyName, sig.Side)
	}
	return token, symbol, nil
}

// ExecuteSignal places a real or dry-run order based on the strategy signal.
// It enforces mutual exclusion: CALL and PUT cannot be active simultaneously.
//
// Safety pipeline: rate limiter → circuit breaker → order placement (with retry).
// If the circuit breaker is open, orders are rejected immediately.
// If the rate limit is exceeded, orders are rejected immediately.
//
// STRATEGY-SPECIFIC ORDER ROUTING:
//   - Strategies in Config.LiveStrategies: real orders when LiveOrders=true
//     and the broker session is live
//   - All other strategies: paper trading only
//
// Real entries also pass the daily max-loss gate, lot sizing, the rate
// limiter and the circuit breaker. Exits pass none of these. The daily
// profit cap lives in stratengine, before dispatch.
func (oe *OrderExecutor) ExecuteSignal(sig model.Signal) {
	prefix := oe.logPrefix()
	defer oe.reportMetrics()

	// Multi-leg signals take the paper-only leg path before any routing,
	// so no leg can ever reach the broker (see legs.go).
	if sig.Leg != "" {
		oe.executeLegPaper(sig)
		return
	}

	var direction string
	switch sig.Action {
	case model.ActionBuy:
		direction = "BUY"
	case model.ActionExit, model.ActionSell:
		direction = "SELL"
	default:
		log.Printf("%s unknown action %q", prefix, sig.Action)
		return
	}
	if sig.Side != model.SideCall && sig.Side != model.SidePut {
		log.Printf("%s signal side %q — cannot determine CALL/PUT side", prefix, sig.Side)
		return
	}
	isExit := direction == "SELL"

	// Every order for one position runs one at a time: a SELL waits for its
	// own in-flight BUY instead of racing it onto a different contract.
	posKey := oe.positionKey(sig)
	kl := oe.keyLock(posKey)
	kl.Lock()
	defer kl.Unlock()

	// ── Routing ──
	// Only allowlisted strategies place real entries. A real exit is sent only against
	// a real tracked entry, so an exit for an entry that was never sent (kill
	// switch, profit cap, paper) can never open a naked short.
	live := oe.liveSession()
	isRealOrderStrategy := oe.IsRealStrategy(sig.StrategyName)
	entry, hasEntry := oe.entry(posKey)
	realEntry := hasEntry && entry.Real
	sendReal := isRealOrderStrategy && live
	if sendReal && !isExit && oe.realEntriesOff.Load() {
		// Dashboard switch: no new real entries. Paper instead, so the
		// strategy still follows the call; open real trades are unaffected.
		sendReal = false
		log.Printf("%s ⏸ %s BUY %s stays paper: real orders are switched off on the dashboard", prefix, sig.StrategyName, sig.Side)
	}
	if isExit && realEntry && live && sig.ExitLots == 0 && sig.ExitKind == "target" && sig.ExitAtPaise > 0 &&
		!entry.Pending && entry.SLOrderID != "" && entry.ExitOrderID == "" {
		// A target exit never sells at market below the target: the
		// position's order rests as a LIMIT SELL at the target instead.
		if oe.exitAtTarget(posKey, entry, sig.ExitAtPaise) {
			return
		}
	}
	if isExit {
		switch {
		case realEntry && sig.ExitLots > 0:
			// Partial exits are paper only: the real position stays whole
			// with its resting stop; the final exit sells all of it.
			log.Printf("%s ℹ️  partial EXIT (%d lots) of REAL %s not sent — paper only; position kept whole: %s", prefix, sig.ExitLots, posKey, sig.Reason)
			return
		case realEntry && entry.ExitOrderID != "":
			log.Printf("%s ⏳ EXIT already pending for %s (order %s) — not sending another SELL", prefix, posKey, entry.ExitOrderID)
			return
		case hasEntry && !entry.Real && entry.Pending:
			// A paper resting BUY still waiting: nothing was bought, so
			// the exit only withdraws it.
			oe.dropEntry(sig)
			log.Printf("%s ✋ paper resting BUY for %s withdrawn before a fill: %s", prefix, posKey, sig.Reason)
			oe.notifyEntryDropped(sig, "exit before the entry filled: "+sig.Reason)
			return
		case realEntry && entry.Pending:
			// The BUY's fill is not known yet. Remember the exit; it is sent
			// the moment the BUY settles as filled (see onBuySettled). A
			// resting entry is cancelled: what filled before that is sold.
			oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitRequested = true })
			if entry.Resting {
				oe.cancelResting(posKey, "exit: "+sig.Reason)
				return
			}
			log.Printf("%s ⏳ EXIT for %s deferred — BUY still settling; will be sent once it fills", prefix, posKey)
			return
		case realEntry && !live:
			oe.alertf("EXIT for REAL position %s %s but no live broker session — position left OPEN, retrying; close manually if it stays open", posKey, entry.Symbol)
			oe.scheduleExitRetry(sig)
			return
		}
		if !realEntry && sendReal {
			log.Printf("%s ℹ️  EXIT for %s has no real entry tracked — handled as paper, no broker order", prefix, posKey)
		}
		sendReal = realEntry && live
	}
	orderMode := "PAPER"
	if sendReal {
		orderMode = "REAL"
	}

	fnoToken, fnoSymbol, err := oe.resolveInstrument(sig, direction)
	if err != nil {
		log.Printf("%s %v", prefix, err)
		if !isExit {
			oe.refuseEntry(sig, fmt.Sprintf("no contract: %v", err))
		}
		return
	}

	idempotencyKey := generateIdempotencyKey(sig)
	log.Printf("%s 🔑 idempotency_key=%s", prefix, idempotencyKey)

	// ── Position gate (entries) ──
	// A BUY is refused while this position is open or pending, or while an
	// opposite-side position exists that it must not coexist with: one of
	// the same strategy, or — for a real BUY — any real one. Paper and real
	// positions don't block each other. The check and the reservation are
	// one step under oe.mu, so two BUYs on different keys can't both pass.
	if !isExit {
		oe.mu.Lock()
		_, instLocked := oe.positionInst[posKey]
		switch {
		case hasEntry || instLocked:
			oe.mu.Unlock()
			log.Printf("%s 🚫 BLOCKED: %s BUY while %s is already open or pending", prefix, sig.Side, posKey)
			// The strategy is not told: the executor holds a position for
			// this key, and the strategy's exit is what closes it. A
			// strategy that sends a BUY believes it is flat, so the two
			// disagree; say so once per stuck entry.
			oe.alertBlocked(posKey, entry, hasEntry, sig)
			return
		case oe.oppositeConflictLocked(sig, sendReal):
			oe.mu.Unlock()
			log.Printf("%s 🚫 BLOCKED: %s BUY for %s while an opposite-side position is active — wait for its exit", prefix, sig.Side, sig.StrategyName)
			oe.refuseEntry(sig, "opposite-side position open")
			return
		}
		if why := oe.accountLimit(fnoToken, fnoSymbol, sendReal); why != "" {
			oe.mu.Unlock()
			log.Printf("%s 🚫 BLOCKED: %s BUY %s for %s: %s", prefix, sig.Side, fnoSymbol, sig.StrategyName, why)
			oe.refuseEntry(sig, why)
			return
		}
		oe.inflight[posKey] = inflightBuy{strategy: sig.StrategyName, side: sig.Side, real: sendReal, token: fnoToken, symbol: fnoSymbol}
		oe.mu.Unlock()
		defer func() {
			oe.mu.Lock()
			delete(oe.inflight, posKey)
			oe.mu.Unlock()
		}()
	}

	// Rate limiter and circuit breaker guard the broker: they apply to real
	// entries only. Paper orders never reach the broker, and exits are never
	// refused — an open position must always be closable.
	if !isExit && sendReal {
		if err := oe.rl.Allow(); err != nil {
			log.Printf("%s 🚫 RATE LIMITED: %s %s %s — too many orders in window (count=%d)",
				prefix, direction, sig.StrategyName, fnoSymbol, oe.rl.Count())
			oe.refuseEntry(sig, "rate limited")
			return
		}
		// Allow (not CurrentState) so an open breaker moves to half-open
		// once its timeout passes and the next entry probes the broker.
		if !oe.cb.Allow() {
			log.Printf("%s 🔌 CIRCUIT OPEN: %s %s %s — broker unreachable, skipping order (failures=%d)",
				prefix, direction, sig.StrategyName, fnoSymbol, oe.cb.Failures())
			oe.refuseEntry(sig, "broker circuit open")
			return
		}
		if pnl, blocked := oe.dayLossBlocked(sig.StrategyName); blocked {
			oe.alertf("DAY LOSS LIMIT: %s daily P&L %d paise (strategy limit -%d, account limit -%d) — real BUY %s refused, exits still allowed",
				sig.StrategyName, pnl, oe.cfg.MaxDayLossPaise, oe.cfg.MaxDayLossTotalPaise, fnoSymbol)
			oe.refuseEntry(sig, "day loss limit")
			return
		}
	}

	ltp := oe.GetLTP(fnoToken)
	log.Printf("%s 📊 [%s] %s %s | token=%s symbol=%s ltp=%d reason=%s",
		prefix, orderMode, direction, sig.StrategyName, fnoToken, fnoSymbol, ltp, sig.Reason)

	if !sendReal {
		oe.executePaper(sig, posKey, direction, fnoToken, fnoSymbol, ltp, idempotencyKey, isRealOrderStrategy)
		return
	}
	qty := entry.Quantity // an exit sells what is held
	if isExit && qty <= 0 {
		oe.alertf("EXIT for %s %s: held quantity unknown — close manually", posKey, fnoSymbol)
		return
	}
	if !isExit {
		q, err := oe.realEntryQty(fnoSymbol)
		if err != nil {
			oe.alertf("real BUY %s %s refused: %v", sig.StrategyName, fnoSymbol, err)
			oe.refuseEntry(sig, err.Error())
			return
		}
		qty = q
	}
	if isExit && realEntry && oe.exitFailedBefore(posKey) {
		// An earlier SELL of this position failed or got lost: look for it
		// at the broker first, like an automatic retry.
		oe.retryExitLocked(sig, 0)
		return
	}
	oe.executeReal(sig, posKey, direction, fnoToken, fnoSymbol, ltp, qty, idempotencyKey)
}

// executePaper simulates an order: position tracking moves as if filled.
// It never touches a real entry (routing sends those to executeReal or
// refuses them).
func (oe *OrderExecutor) executePaper(sig model.Signal, posKey, direction, fnoToken, fnoSymbol string, ltp int64, key string, isRealOrderStrategy bool) {
	prefix := oe.logPrefix()
	dryRunOrderID := fmt.Sprintf("PAPER_%s_%s_%d", sig.StrategyName, direction, time.Now().UnixMilli())
	paperReason := "DRY-RUN"
	if !isRealOrderStrategy {
		paperReason = "PAPER (strategy not enabled for real orders)"
	}
	held, _ := oe.entry(posKey)
	lot, qty := held.LotSize, held.Quantity
	if direction == "BUY" {
		var err error
		if lot, err = oe.contractLot(fnoSymbol); err != nil {
			log.Printf("%s 🚫 paper BUY %s %s refused: %v", prefix, sig.StrategyName, fnoSymbol, err)
			oe.refuseEntry(sig, err.Error())
			return
		}
		lots := sig.Lots
		if lots <= 0 {
			lots = oe.lotsFor(fnoSymbol)
		}
		qty = lots * lot
	}
	fill := oe.paperFill(direction, fnoToken, ltp)
	if direction == "SELL" {
		fill = paperLevelFill(sig, ltp, fill)
	}
	if direction == "BUY" && restingEntry(sig) {
		f, ok := oe.paperRestingFill(sig, fnoToken, ltp)
		if !ok && time.Until(sig.EntryExpiresAt) > 0 {
			// Like the real LIMIT: rest until the price comes back to the
			// limit or the call's window ends.
			oe.restPaper(sig, posKey, fnoToken, fnoSymbol, key, qty, lot, f)
			return
		}
		if !ok {
			why := fmt.Sprintf("paper resting BUY %s not filled: price %d above limit %d", fnoSymbol, f, sig.EntryLimitPaise)
			log.Printf("%s 📋 %s", prefix, why)
			oe.notifyEntryDropped(sig, why)
			return
		}
		fill = f
	}
	log.Printf("%s 📋 %s: would %s %d of %s (%s) at LTP=%d (paper fill %d)",
		prefix, paperReason, direction, qty, fnoSymbol, fnoToken, ltp, fill)
	ltp = fill

	if direction == "BUY" {
		oe.setPositionInstrument(sig, fnoToken, fnoSymbol)
		oe.mu.Lock()
		oe.entryOrders[posKey] = OrderRecord{
			OrderID:       dryRunOrderID,
			ClientOrderID: key,
			Symbol:        fnoSymbol,
			Token:         fnoToken,
			Side:          direction,
			Quantity:      qty,
			LotSize:       lot,
			Price:         ltp,
			Timestamp:     time.Now(),
			StrategyName:  sig.StrategyName,
			PositionSide:  string(sig.Side),
			IndexToken:    sig.Token,
			IndexExchange: sig.Exchange,
		}
		oe.mu.Unlock()
		log.Printf("%s 📝 DRY-RUN: Entry order tracked: %s → orderID=%s", prefix, posKey, dryRunOrderID)
		oe.reportFill(sig, direction, ltp, qty, false)
		return
	}

	entryOrder, hadEntry := oe.entry(posKey)
	if sig.ExitLots > 0 && lot <= 0 {
		// Saved before LotSize existed. Unknown in the master too: sell all.
		lot, _ = oe.contractLot(fnoSymbol)
	}
	if part := sig.ExitLots * lot; hadEntry && part > 0 && part < entryOrder.Quantity {
		left := entryOrder.Quantity - part
		oe.updateEntry(posKey, func(r *OrderRecord) { r.Quantity = left })
		log.Printf("%s 🔗 DRY-RUN: partial SELL %s of %d (%d lots), %d left | Entry: ₹%.2f → Exit: ₹%.2f | P&L: ₹%.2f",
			prefix, dryRunOrderID, part, sig.ExitLots, left,
			float64(entryOrder.Price)/100, float64(ltp)/100, float64(ltp-entryOrder.Price)/100*float64(part))
		oe.reportPartialFill(sig, ltp, part)
		return
	}
	if hadEntry {
		log.Printf("%s 🔗 DRY-RUN: SELL order %s closes BUY order %s | Entry: ₹%.2f → Exit: ₹%.2f | P&L: ₹%.2f",
			prefix, dryRunOrderID, entryOrder.OrderID,
			float64(entryOrder.Price)/100, float64(ltp)/100,
			float64(ltp-entryOrder.Price)/100*float64(entryOrder.Quantity))
	}
	oe.mu.Lock()
	delete(oe.entryOrders, posKey)
	oe.mu.Unlock()
	oe.clearPositionInstrument(sig)
	// An exit with nothing to close is not a trade.
	if hadEntry {
		oe.reportFill(sig, direction, ltp, entryOrder.Quantity, false)
	}
}

// paperFillPrice applies paper slippage to an LTP: buys pay more, sells
// get less, never below one tick (5 paise). No LTP stays 0 (no fill).
func (oe *OrderExecutor) paperFillPrice(direction string, ltp int64) int64 {
	if ltp <= 0 {
		return 0
	}
	slip := ltp * oe.cfg.PaperSlippageBps / 10000
	if slip < oe.cfg.PaperSlippageMinPaise {
		slip = oe.cfg.PaperSlippageMinPaise
	}
	if slip <= 0 {
		return ltp
	}
	if direction == "BUY" {
		return ltp + slip
	}
	if p := ltp - slip; p > 5 {
		return p
	}
	return 5
}

// QuoteSource gives a fresh two-sided quote for paper fills.
type QuoteSource interface {
	BidAsk(token string, now time.Time) (bid, ask int64, ok bool)
}

// SetQuoteSource makes paper fills cross the real spread when a fresh quote
// exists (buy at ask, sell at bid). Real orders are unaffected.
func (oe *OrderExecutor) SetQuoteSource(q QuoteSource) {
	oe.mu.Lock()
	oe.quotes = q
	oe.mu.Unlock()
}

// paperFill is the paper fill price: quoted ask/bid when fresh, else
// paperFillPrice (LTP ± slippage), so an exit always fills.
func (oe *OrderExecutor) paperFill(direction, token string, ltp int64) int64 {
	oe.mu.RLock()
	defer oe.mu.RUnlock()
	return oe.paperFillLocked(direction, token, ltp)
}

// paperFillLocked is paperFill's logic for a caller that already holds
// oe.mu (read or write). It must not itself take oe.mu — RWMutex is not
// reentrant, so a second Lock/RLock from inside a held Lock deadlocks.
func (oe *OrderExecutor) paperFillLocked(direction, token string, ltp int64) int64 {
	if oe.quotes != nil {
		if bid, ask, ok := oe.quotes.BidAsk(token, time.Now()); ok {
			if direction == "BUY" {
				return ask
			}
			return bid
		}
	}
	return oe.paperFillPrice(direction, ltp)
}

// executeReal sends an order to the broker and settles it. The position
// only changes state on broker evidence: an entry is recorded once accepted
// (provisionally if the outcome is unknown), and an exit closes the
// position only once the broker reports it complete or already flat.
func (oe *OrderExecutor) executeReal(sig model.Signal, posKey, direction, fnoToken, fnoSymbol string, ltp, qty int64, key string) {
	prefix := oe.logPrefix()
	isExit := direction == "SELL"

	// ── Protective stop (exits) ──
	// Cancel the resting stop and confirm it before selling, so the stop
	// and this SELL can never both fill. A stop that already filled closed
	// the position: nothing to sell.
	if isExit && oe.stopMode() && oe.cfg.ExitModifiesStop {
		if oe.exitByStopModify(sig, posKey, fnoToken, fnoSymbol, ltp, key) {
			return
		}
	}
	if isExit {
		if qty = oe.checkRestoredExit(sig, posKey, qty); qty <= 0 {
			return
		}
	}
	if isExit && oe.stopMode() {
		switch oe.cancelStopForExit(sig, posKey) {
		case stopFilled:
			return
		case stopUnknown:
			oe.scheduleExitRetry(sig)
			return
		}
		if rec, ok := oe.entry(posKey); ok && rec.Quantity > 0 && rec.Quantity < qty {
			qty = rec.Quantity
		}
	}

	// ── Price ── (0 = MARKET). A chased BUY needs a price to start from;
	// an exit without one goes out as MARKET.
	limitPrice := oe.orderPrice(direction, fnoToken, ltp)
	var trigger int64 // > 0: a resting STOPLOSS_LIMIT BUY
	resting := !isExit && restingEntry(sig)
	if resting {
		limitPrice, trigger = oe.restingOrderSpec(sig, ltp)
	}
	if limitPrice <= 0 && !isExit && oe.chaseMode() {
		oe.alertf("real BUY %s %s refused: no price (LTP/quote) to build a LIMIT from", sig.StrategyName, fnoSymbol)
		oe.refuseEntry(sig, "no price (LTP/quote) to build a LIMIT from")
		return
	}
	if !isExit {
		est := limitPrice
		if est <= 0 {
			est = ltp
		}
		if need, have, short := oe.marginShort(est, qty); short {
			oe.alertf("real BUY %s %s refused: needs ~%s with buffer, available margin %s",
				sig.StrategyName, fnoSymbol, paiseToRupees(need), paiseToRupees(have))
			oe.refuseEntry(sig, fmt.Sprintf("not enough margin: needs ~%s with buffer, available %s", paiseToRupees(need), paiseToRupees(have)))
			return
		}
	}

	var st stageTimes
	if !sig.EmittedAt.IsZero() {
		st.toExecutor = time.Since(sig.EmittedAt)
	}
	if !sig.TriggerAt.IsZero() {
		st.triggerAt, st.triggerLagMS = sig.TriggerAt, sig.TriggerLagMS
		st.recvToExec = time.Since(sig.TriggerAt)
	}

	// ── Intent ──
	// Record what is about to be sent, and persist it, before the broker
	// sees the order. A crash anywhere after placeOrder then restarts with
	// a Pending entry (or an exit marked by tag) that ResumeSettlement
	// settles from the order book by ordertag — never a real position the
	// executor does not know about.
	if isExit {
		oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = "tag:" + key })
		oe.journalExitIntent(sig, posKey, fnoToken, fnoSymbol, qty, key)
		if err := oe.persistIntentNow(); err != nil {
			// Never block an exit: send it anyway.
			log.Printf("%s ⚠️  exit intent for %s not persisted (%v) — sending anyway", prefix, posKey, err)
		}
	} else {
		t0 := time.Now()
		if !oe.journalEntryIntent(sig, posKey, fnoToken, fnoSymbol, qty, key) {
			return
		}
		st.journal = time.Since(t0)
		oe.storeEntry(sig, OrderRecord{
			ClientOrderID: key,
			Symbol:        fnoSymbol,
			Token:         fnoToken,
			Side:          direction,
			Quantity:      qty,
			Price:         ltp,
			Real:          true,
			Pending:       true,
			Timestamp:     time.Now(),
			StrategyName:  sig.StrategyName,
			PositionSide:  string(sig.Side),
			StopPaise:     sig.StopPaise,
			TargetPaise:   sig.TargetPaise,
			Resting:       resting,
			Variety:       entryVariety(trigger),
			RestUntil:     sig.EntryExpiresAt,
		})
		t0 = time.Now()
		err := oe.persistIntentNow()
		st.persist = time.Since(t0)
		if err != nil {
			oe.dropEntry(sig)
			oe.ledgerApply(oms.Event{ClientOrderID: key, State: oms.StateAbsent, Reason: "not sent: snapshot persist failed"})
			oe.alertf("BUY %s %s NOT sent: order intent could not be persisted (%v)", sig.StrategyName, fnoSymbol, err)
			return
		}
	}

	// SELL ordering: send SELL to broker first, cancel GTT after. If a GTT
	// fired first, the broker rejects the SELL as "position flat"; that is
	// a completed exit, not a failure.
	var orderID string
	var sellPositionFlat bool
	var rejectErr error // broker refused the order on its merits
	runCB := oe.cb.Execute
	if isExit {
		runCB = oe.cb.ExecuteAlways
	}
	sendStart := time.Now()
	cbErr := runCB(func() error {
		attempt := orderAttempt{
			tag: key,
			place: func(tag string) (string, error) {
				return oe.placeOrder(fnoSymbol, fnoToken, direction, limitPrice, trigger, qty, tag)
			},
			orderBook:    oe.readOrderBook,
			refresh:      oe.RefreshSession,
			isFinal:      func(err error) bool { return isExit && isPositionFlatError(err) },
			lookupDelays: defaultLookupDelays,
		}
		var err error
		orderID, err = attempt.run()
		if err == nil {
			return nil
		}
		if isExit && isPositionFlatError(err) {
			log.Printf("%s ✅ SELL skipped — position already flat at broker (GTT booked first): %v", prefix, err)
			sellPositionFlat = true
			return nil
		}
		log.Printf("%s ❌ ORDER FAILED: %s %s %s tag=%s — %v", prefix, direction, fnoSymbol, fnoToken, key, err)
		if !isBrokerFault(err) {
			// A rejection (margin, RMS, bad params) proves the broker is
			// reachable: it must not count toward opening the breaker.
			rejectErr = err
			return nil
		}
		return err
	})
	if cbErr == nil && rejectErr != nil {
		cbErr = rejectErr
	}
	st.placeAck = time.Since(sendStart)
	st.failed = cbErr != nil
	oe.journalPlacement(key, orderID, cbErr, sellPositionFlat)
	oe.logStages(direction, sig.StrategyName, fnoSymbol, st)

	if cbErr != nil {
		switch {
		case errors.Is(cbErr, ErrOrderStateUnknown):
			oe.settleUnknown(sig, posKey, direction, fnoToken, fnoSymbol, ltp, qty, key)
		case cbErr == circuitbreaker.ErrCircuitOpen:
			log.Printf("%s 🔌 CIRCUIT OPEN during execution — order rejected", prefix)
			if isExit {
				oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = "" })
				oe.rearmStop(posKey)
				oe.scheduleExitRetry(sig)
			} else {
				oe.dropEntry(sig)
				oe.notifyEntryDropped(sig, "entry refused: broker circuit open")
			}
		default:
			log.Printf("%s ❌ ORDER FAILED (circuit breaker failures %d/%d): %v",
				prefix, oe.cb.Failures(), oe.cfg.CBMaxFailures, cbErr)
			if isExit {
				oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = "" })
				oe.rearmStop(posKey)
				oe.exitAlertf(posKey, "EXIT FAILED — %s position still OPEN at broker, retrying: %v", fnoSymbol, cbErr)
				oe.scheduleExitRetry(sig)
			} else {
				oe.dropEntry(sig)
				// Nothing was bought (Angel refused it, e.g. no margin): tell
				// the strategy so it forgets the trade, with the broker's words.
				oe.alertf("real BUY %s %s rejected by the broker: %v", sig.StrategyName, fnoSymbol, cbErr)
				oe.notifyEntryDropped(sig, fmt.Sprintf("entry refused: broker rejected the order: %v", cbErr))
				log.Printf("%s 🔄 BUY failed — no entry recorded, %s free for the next signal", prefix, posKey)
			}
		}
		return
	}

	if sellPositionFlat {
		// "No holdings" / "net quantity" can also mean the SELL was larger
		// than what is held. Only the broker's net position says flat.
		held, perr := oe.brokerNetQty(fnoSymbol, fnoToken)
		switch {
		case perr != nil:
			oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = "" })
			oe.rearmStop(posKey)
			oe.exitAlertf(posKey, "SELL %s rejected as flat but broker positions unreadable (%v) — %s kept OPEN, retrying", fnoSymbol, perr, posKey)
			oe.scheduleExitRetry(sig)
		case held != 0:
			oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = "" })
			oe.rearmStop(posKey)
			oe.exitAlertf(posKey, "SELL %s rejected as flat but broker still holds %d — %s kept OPEN, retrying", fnoSymbol, held, posKey)
			oe.scheduleExitRetry(sig)
		default:
			// Closed at the exchange (GTT) at a price we don't know: book
			// the exit at LTP so P&L doesn't carry a phantom open trade.
			oe.finalizeExit(sig)
			oe.reportFill(sig, direction, ltp, qty, true)
		}
		return
	}

	if resting {
		// The order rests at the exchange: the worker does not wait for it.
		kind := "LIMIT"
		if trigger > 0 {
			kind = fmt.Sprintf("STOPLOSS_LIMIT trigger %d", trigger)
		}
		log.Printf("%s 🎯 resting BUY %s %s orderID=%s: %s limit %d qty=%d (ltp %d) — exchange fills it, settled by push/poll",
			prefix, sig.StrategyName, fnoSymbol, orderID, kind, limitPrice, qty, ltp)
		rec, _ := oe.entry(posKey)
		rec.OrderID, rec.Price = orderID, limitPrice
		oe.followResting(sig, posKey, rec)
		return
	}

	// ── Fill confirmation ──
	// An accepted order is not a filled one: the broker can still reject it
	// (e.g. margin). Use the real average price, not the signal-time LTP.
	fill, ferr := oe.awaitFill(orderID, "NORMAL", direction, fnoSymbol, fnoToken, qty, limitPrice)
	if ferr == nil {
		oe.journalFill(key, orderID, fill, "fill-confirm")
	}
	if isExit {
		oe.settleExit(sig, posKey, fnoSymbol, fnoToken, orderID, "NORMAL", ltp, qty, fill, ferr)
		return
	}
	if ferr == nil && fill.Rejected() {
		log.Printf("%s ❌ BUY %s AFTER ACCEPT: %s orderID=%s — %s",
			prefix, strings.ToUpper(fill.Status), fnoSymbol, orderID, fill.Text)
		oe.dropEntry(sig)
		return
	}
	filled, fillPrice := oe.fillOutcome(direction, fnoSymbol, orderID, ltp, fill, ferr)

	rec := OrderRecord{
		OrderID:       orderID,
		ClientOrderID: key,
		Symbol:        fnoSymbol,
		Token:         fnoToken,
		Side:          direction,
		Quantity:      qty,
		Price:         fillPrice,
		Real:          true,
		Timestamp:     time.Now(),
		StrategyName:  sig.StrategyName,
		PositionSide:  string(sig.Side),
		StopPaise:     sig.StopPaise,
		TargetPaise:   sig.TargetPaise,
	}
	if filled {
		rec, _ = oe.filledEntry(rec, fill)
		oe.commitEntry(sig, rec)
		log.Printf("%s 📝 Entry tracked: %s → orderID=%s price=%d qty=%d", prefix, posKey, orderID, rec.Price, rec.Quantity)
		oe.reportFill(sig, direction, rec.Price, rec.Quantity, true)
		return
	}
	// Accepted but not confirmed filled: track it as Pending (blocks a
	// second BUY, defers exits, no GTTs on an unfilled order) and settle
	// it from the book in the background.
	rec.Pending = true
	oe.storeEntry(sig, rec)
	log.Printf("%s ⚠️  BUY %s not confirmed filled yet (status=%q, err=%v) — pending, following in background", prefix, orderID, fill.Status, ferr)
	oe.pollOrderAsync(posKey, "BUY "+orderID, orderID, matchByID(orderID), func(oid string, f fillResult) {
		oe.onBuySettled(sig, oid, f)
	}, nil)
}

// fillOutcome reports whether an order filled (fully or partly) and the
// price to book: the broker's average, else ltp.
func (oe *OrderExecutor) fillOutcome(direction, symbol, orderID string, ltp int64, fill fillResult, ferr error) (bool, int64) {
	prefix := oe.logPrefix()
	filled := ferr == nil && (fill.Status == "complete" || fill.Partial())
	if filled && fill.AvgPricePaise <= 0 {
		log.Printf("%s ⚠️  FILLED but average price unreadable: %s orderID=%s — using ltp", prefix, symbol, orderID)
	}
	fillPrice := ltp
	if filled && fill.AvgPricePaise > 0 {
		fillPrice = fill.AvgPricePaise
		log.Printf("%s ✅ FILLED: %s %s orderID=%s avg=%d paise (ltp was %d)", prefix, direction, symbol, orderID, fillPrice, ltp)
	}
	return filled, fillPrice
}

// settleExit applies the inline fill result of a real exit order: closed,
// ended without a fill (re-armed by applyExitResult), or still working
// (followed in the background). Caller holds the position lock.
func (oe *OrderExecutor) settleExit(sig model.Signal, posKey, fnoSymbol, fnoToken, orderID, variety string, ltp, qty int64, fill fillResult, ferr error) {
	prefix := oe.logPrefix()
	if ferr == nil && fill.terminal() && fill.Status != "complete" {
		oe.applyExitResult(sig, orderID, fill)
		return
	}
	filled, fillPrice := oe.fillOutcome("SELL", fnoSymbol, orderID, ltp, fill, ferr)
	if filled && fill.Status == "complete" {
		entryOrder, _ := oe.entry(posKey)
		log.Printf("%s 🔗 SELL %s closes BUY %s | Entry: ₹%.2f → Exit: ₹%.2f | P&L: ₹%.2f",
			prefix, orderID, entryOrder.OrderID,
			float64(entryOrder.Price)/100, float64(fillPrice)/100,
			float64(fillPrice-entryOrder.Price)/100*float64(qty))
		oe.finalizeExit(sig)
		oe.reportFill(sig, "SELL", fillPrice, qty, true)
		return
	}

	// Exit accepted but not complete: the position is still (partly) open.
	// Keep the entry and its GTT stop loss until the broker says complete.
	log.Printf("%s ⏳ SELL %s not confirmed filled (status=%q, err=%v) — position kept open with GTT protection, following in background",
		prefix, orderID, fill.Status, ferr)
	oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = orderID })
	oe.pollOrderAsync(posKey, "SELL "+orderID, orderID, matchByID(orderID), func(_ string, f fillResult) {
		oe.applyExitResult(sig, orderID, f)
	}, nil)
	oe.keepSellMoving(posKey, orderID, variety, fnoSymbol, fnoToken, qty)
}

// settleUnknown handles an order whose outcome could not be settled
// inline. The position is marked so nothing else is sent for it, and the
// order book is followed in the background by the attempt's tags.
func (oe *OrderExecutor) settleUnknown(sig model.Signal, posKey, direction, fnoToken, fnoSymbol string, ltp, qty int64, key string) {
	prefix := oe.logPrefix()
	oe.alertf("ORDER STATE UNKNOWN — %s %s ordertag=%s/%s; following order book in background",
		direction, fnoSymbol, key, retryTag(key))
	match := matchByTags(key, retryTag(key))

	if direction == "BUY" {
		// A resting entry keeps its resting state: once its order shows
		// in the book it gets its id, its window expiry and an exit's
		// cancel, like one whose placement was acknowledged.
		prev, _ := oe.entry(posKey)
		if prev.Resting {
			match = oe.adoptUnknownResting(posKey, match)
		}
		// Provisional real entry: blocks a second BUY, defers exits, and
		// lets the background settle adopt it with GTT protection.
		oe.storeEntry(sig, OrderRecord{
			Resting:       prev.Resting,
			Variety:       prev.Variety,
			RestUntil:     prev.RestUntil,
			ExitRequested: prev.ExitRequested,
			ClientOrderID: key,
			Symbol:        fnoSymbol,
			Token:         fnoToken,
			Side:          direction,
			Quantity:      qty,
			Price:         ltp,
			Real:          true,
			Pending:       true,
			Timestamp:     time.Now(),
			StrategyName:  sig.StrategyName,
			PositionSide:  string(sig.Side),
			StopPaise:     sig.StopPaise,
			TargetPaise:   sig.TargetPaise,
		})
		oe.pollOrderAsync(posKey, "unknown BUY "+key, "", match, func(orderID string, f fillResult) {
			log.Printf("%s unknown BUY %s settled: orderID=%s status=%s", prefix, key, orderID, f.Status)
			oe.onBuySettled(sig, orderID, f)
		}, func() {
			log.Printf("%s ✅ unknown BUY %s settled: never reached broker — clearing", prefix, key)
			oe.ledgerApply(oms.Event{ClientOrderID: key, State: oms.StateAbsent, Reason: "not in order book", Source: "poll"})
			oe.dropEntry(sig)
		})
		return
	}

	oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = "tag:" + key })
	oe.pollOrderAsync(posKey, "unknown SELL "+key, "", oe.adoptOpenSell(posKey, "tag:"+key, fnoSymbol, fnoToken, qty, match), func(orderID string, f fillResult) {
		log.Printf("%s unknown SELL %s settled: orderID=%s status=%s", prefix, key, orderID, f.Status)
		oe.applyExitResult(sig, orderID, f)
	}, func() {
		oe.ledgerApply(oms.Event{ClientOrderID: key, State: oms.StateAbsent, Reason: "not in order book", Source: "poll"})
		oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = "" })
		oe.rearmStop(posKey)
		oe.noteLostSell(posKey, key)
		oe.exitAlertf(posKey, "unknown SELL %s never reached broker — %s position still OPEN, retrying", key, fnoSymbol)
		oe.scheduleExitRetry(sig)
	})
}

// placeOrder builds and sends the order request. price > 0 sends a LIMIT
// at that price; 0 sends MARKET.
func (oe *OrderExecutor) placeOrder(fnoSymbol, fnoToken, direction string, price, trigger, qty int64, tag string) (string, error) {
	params := oe.buildOrderParams(fnoSymbol, fnoToken, direction, price, trigger, qty, tag)

	api := oe.brokerAPI()
	if api == nil {
		return "", errNoSession
	}
	return api.PlaceOrder(params)
}

// buildOrderParams builds the Angel One placeOrder payload: a LIMIT at
// price when price > 0, else MARKET; with trigger > 0 a STOPLOSS_LIMIT
// (variety STOPLOSS) that the exchange fires at trigger and fills at most
// at price. tag is sent as ordertag so the order can be found in the order
// book if the placement response is lost.
func (oe *OrderExecutor) buildOrderParams(fnoSymbol, fnoToken, direction string, price, trigger, qty int64, tag string) map[string]any {
	orderType := "MARKET"
	if price > 0 {
		orderType = "LIMIT"
	}
	variety := "NORMAL"
	if trigger > 0 && price > 0 {
		orderType, variety = "STOPLOSS_LIMIT", stopVariety
	}
	params := map[string]any{
		"variety":         variety,
		"tradingsymbol":   fnoSymbol,
		"symboltoken":     fnoToken,
		"transactiontype": direction,
		"exchange":        oe.exchangeFor(fnoSymbol),
		"ordertype":       orderType,
		"producttype":     oe.cfg.FNOProductType,
		"duration":        "DAY",
		"quantity":        fmt.Sprintf("%d", qty),
		"ordertag":        tag,
	}

	if price > 0 {
		params["price"] = paiseToRupees(price) // rupees string, tick-aligned, no float
	}
	if variety == stopVariety {
		params["triggerprice"] = paiseToRupees(trigger)
	}
	return params
}

// gttTargetPaise is the GTT target bps basis points above entry, floored
// to the tick.
func gttTargetPaise(entryPaise, bps, tickPaise int64) int64 {
	return floorTick(entryPaise*(10000+bps)/10000, tickPaise)
}

// gttStopLossPaise is the GTT stop trigger (entry − sl, raised to the tick
// so it fires no later than intended) and its limit 50 paise below
// (lowered to the tick so the sell still fills on a fast drop).
func gttStopLossPaise(entryPaise, slPaise, tickPaise int64) (trigger, limit int64) {
	trigger = ceilTick(entryPaise-slPaise, tickPaise)
	limit = floorTick(trigger-50, tickPaise)
	if limit <= 0 {
		limit = trigger
	}
	return trigger, limit
}

func floorTick(p, tick int64) int64 {
	if tick <= 1 {
		return p
	}
	return p / tick * tick
}

func ceilTick(p, tick int64) int64 {
	if tick <= 1 {
		return p
	}
	return (p + tick - 1) / tick * tick
}

func paiseToRupees(p int64) string { return fmt.Sprintf("%d.%02d", p/100, p%100) }

func (oe *OrderExecutor) tickPaise() int64 {
	if oe.cfg.FNOTickPaise > 0 {
		return oe.cfg.FNOTickPaise
	}
	return 5 // NSE F&O options tick
}

// placeTargetGTT places a GTT SELL rule GTTTargetBps above the entry
// price, or nothing when GTTTargetBps is 0.
func (oe *OrderExecutor) placeTargetGTT(posKey, fnoSymbol, fnoToken string, entryPricePaise, qty int64) string {
	if oe.cfg.GTTTargetBps <= 0 {
		return ""
	}
	api := oe.brokerAPI()
	if api == nil || entryPricePaise <= 0 {
		oe.alertf("GTT TARGET not placed for %s: entry price unknown (%d) — position has no exchange-side target", posKey, entryPricePaise)
		return ""
	}
	targetPriceRupees := paiseToRupees(gttTargetPaise(entryPricePaise, oe.cfg.GTTTargetBps, oe.tickPaise()))
	params := map[string]any{
		"tradingsymbol":   fnoSymbol,
		"symboltoken":     fnoToken,
		"exchange":        oe.exchangeFor(fnoSymbol),
		"transactiontype": "SELL",
		"producttype":     oe.cfg.FNOProductType,
		"price":           targetPriceRupees,
		"triggerprice":    targetPriceRupees, // trigger = target for limit sell
		"qty":             fmt.Sprintf("%d", qty),
		"timeperiod":      365,
	}
	gttID, err := api.GTTCreateRule(params)
	if err != nil {
		oe.alertf("GTT TARGET failed for %s: %v — position has no exchange-side target", posKey, err)
		return ""
	}
	log.Printf("%s 🎯 GTT TARGET placed: %s SELL %d @ %s (%d bps over entry %s) gttID=%s",
		oe.logPrefix(), fnoSymbol, qty, targetPriceRupees, oe.cfg.GTTTargetBps, paiseToRupees(entryPricePaise), gttID)
	return gttID
}

// placeStopLossGTT places a GTT SELL rule at FNO entry price minus
// FNOStopLossPaise, so the exchange can square off the position even if
// our process is unreachable or the WS feed stalls when SL hits. It runs
// synchronously under the position lock and returns the rule ID ("" on
// failure, with an operator alert).
//
// Trigger: entry - StopLossPaise. Limit price: trigger - 50 paise so the
// SELL fills even when the option premium drops fast through the level.
func (oe *OrderExecutor) placeStopLossGTT(posKey, fnoSymbol, fnoToken string, entryPricePaise, qty int64) string {
	if oe.cfg.FNOStopLossPaise <= 0 {
		return ""
	}
	api := oe.brokerAPI()
	if api == nil || entryPricePaise <= 0 {
		oe.alertf("GTT STOPLOSS not placed for %s: entry price unknown (%d) — position has NO exchange-side stop loss", posKey, entryPricePaise)
		return ""
	}
	if entryPricePaise-oe.cfg.FNOStopLossPaise <= 0 {
		oe.alertf("GTT STOPLOSS skipped for %s: trigger would be ≤0 (entry=%d, sl=%d) — position has NO exchange-side stop loss",
			posKey, entryPricePaise, oe.cfg.FNOStopLossPaise)
		return ""
	}
	triggerPaise, limitPaise := gttStopLossPaise(entryPricePaise, oe.cfg.FNOStopLossPaise, oe.tickPaise())
	params := map[string]any{
		"tradingsymbol":   fnoSymbol,
		"symboltoken":     fnoToken,
		"exchange":        oe.exchangeFor(fnoSymbol),
		"transactiontype": "SELL",
		"producttype":     oe.cfg.FNOProductType,
		"price":           paiseToRupees(limitPaise),
		"triggerprice":    paiseToRupees(triggerPaise),
		"qty":             fmt.Sprintf("%d", qty),
		"timeperiod":      365,
	}
	gttID, err := api.GTTCreateRule(params)
	if err != nil {
		oe.alertf("GTT STOPLOSS failed for %s: %v — position has NO exchange-side stop loss", posKey, err)
		return ""
	}
	log.Printf("%s 🛡️  GTT STOPLOSS placed: %s SELL %d @ %s (trigger %s) gttID=%s",
		oe.logPrefix(), fnoSymbol, qty, paiseToRupees(limitPaise), paiseToRupees(triggerPaise), gttID)
	return gttID
}

// cancelPairedGTTs removes both paired GTT rules (target + stop loss) of
// a position that is closed or never filled. Called from dropEntry under
// the position lock, before the entry (and its rule IDs) is deleted.
func (oe *OrderExecutor) cancelPairedGTTs(posKey string) {
	api := oe.brokerAPI()
	if api == nil {
		return
	}
	entryOrder, hasEntry := oe.entry(posKey)
	if !hasEntry || (entryOrder.GttRuleID == "" && entryOrder.GttSLRuleID == "") {
		return
	}
	// Synchronous, under the position lock: a leftover SELL rule on a flat
	// position can open a naked short when it triggers, so every cancel is
	// confirmed (one retry) and a failure reaches an operator. A rule that
	// already triggered (it may be what closed the position) can't be
	// cancelled; that is expected and only logged.
	for _, g := range []struct{ label, id string }{{"TARGET", entryOrder.GttRuleID}, {"STOPLOSS", entryOrder.GttSLRuleID}} {
		if g.id == "" {
			continue
		}
		var err error
		for attempt := 0; attempt < 2; attempt++ {
			if _, err = api.GTTCancelRule(map[string]any{
				"id":          g.id,
				"symboltoken": entryOrder.Token,
				"exchange":    oe.exchangeFor(entryOrder.Symbol),
			}); err == nil {
				break
			}
		}
		switch {
		case err == nil:
			log.Printf("%s 🗑️  GTT %s cancelled: %s gttID=%s", oe.logPrefix(), g.label, posKey, g.id)
		case gttAlreadyGone(err):
			log.Printf("%s GTT %s for %s gttID=%s already triggered/gone: %v", oe.logPrefix(), g.label, posKey, g.id, err)
		default:
			oe.alertf("GTT %s rule %s for %s %s not cancelled (%v) — cancel it manually in Angel One: if it triggers on a flat position it sells short",
				g.label, g.id, posKey, entryOrder.Symbol, err)
		}
	}
}

// gttAlreadyGone reports a cancel failure meaning the rule no longer exists
// or already fired.
func gttAlreadyGone(err error) bool {
	s := strings.ToLower(err.Error())
	for _, m := range []string{"triggered", "not found", "does not exist", "already cancelled", "invalid rule"} {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// isPositionFlatError returns true if the broker error indicates the SELL
// was rejected because there is no open position to square off. This
// happens when a paired GTT TARGET already booked the exit at the
// exchange before our system SELL reached the broker.
//
// Conservative substring match: covers Angel One's known rejection codes
// for "no holdings" / "net quantity less than order quantity". If a new
// rejection phrase appears, log and add it here — do NOT widen the match
// to anything that could swallow real broker failures.
func isPositionFlatError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	switch {
	case strings.Contains(s, "ab1018"): // No Holdings Available
		return true
	case strings.Contains(s, "ab1014"): // Order Quantity Cannot Be More Than Net Quantity
		return true
	case strings.Contains(s, "no holdings"):
		return true
	case strings.Contains(s, "net quantity"):
		return true
	case strings.Contains(s, "no position"):
		return true
	case strings.Contains(s, "insufficient holdings"):
		return true
	case strings.Contains(s, "square off"):
		return true
	}
	return false
}

// generateIdempotencyKey creates the order key, sent as ordertag. An entry
// with a market timestamp gets a deterministic key (strategy, side,
// action, token, SignalTS), so the same signal replayed maps to the same
// claimed intent and is refused. Everything else — exits, retries,
// signals without SignalTS — gets a unique key from the current time:
// exits are never refused, so they must never collide with an earlier one.
func generateIdempotencyKey(sig model.Signal) string {
	data := fmt.Sprintf("%s:%s:%s:%d", sig.StrategyName, sig.Side, sig.Action, time.Now().UnixNano())
	if sig.Action == model.ActionBuy && !sig.SignalTS.IsZero() {
		data = fmt.Sprintf("%s:%s:%s:%s:%d", sig.StrategyName, sig.Side, sig.Action, sig.Token, sig.SignalTS.UnixNano())
	}
	hash := sha256.Sum256([]byte(data))
	return fmt.Sprintf("%x", hash[:8]) // 16-char hex prefix
}

// GetEntryOrders returns a snapshot of all tracked entry orders.
// Useful for debugging and frontend display.
func (oe *OrderExecutor) GetEntryOrders() map[string]OrderRecord {
	oe.mu.RLock()
	defer oe.mu.RUnlock()

	snapshot := make(map[string]OrderRecord, len(oe.entryOrders))
	for k, v := range oe.entryOrders {
		snapshot[k] = v
	}
	return snapshot
}

// GetEntryOrder retrieves the entry order for a specific position.
// Returns the record and true if found, zero value and false otherwise.
func (oe *OrderExecutor) GetEntryOrder(strategyName string, side model.PositionSide) (OrderRecord, bool) {
	key := strategyName + "|" + string(side)
	oe.mu.RLock()
	defer oe.mu.RUnlock()

	order, ok := oe.entryOrders[key]
	return order, ok
}

// PaperSlippage is the per-side slippage a paper fill at ltp would take
// (paise), for callers estimating round-trip costs.
func (oe *OrderExecutor) PaperSlippage(ltp int64) int64 {
	if ltp <= 0 {
		return 0
	}
	return oe.paperFillPrice("BUY", ltp) - ltp
}
