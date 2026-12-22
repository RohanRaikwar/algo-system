package stratengine

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"trading-systemv1/config"
)

// Config holds configuration for the strategy engine service.
type Config struct {
	// Redis connection
	RedisAddr     string
	RedisPassword string

	// Consumer group settings for Redis Streams
	ConsumerGroup string
	ConsumerName  string

	// Tokens to subscribe to (format: "exchange:token,exchange:token,...")
	SubscribeTokenKeys []string

	// Snapshot persistence
	SnapshotKey       string // Redis key for strategy snapshot
	SnapshotIntervalS int    // seconds between snapshots

	// Signal journal
	JournalPath string // SQLite path for signal journal

	// Strategy parameters
	Qty int64 // default quantity per trade

	// Operational
	NotifyWebhook string // webhook URL for signal notifications
	KillSwitch    bool   // global kill-switch: block new entries, allow exits
	MetricsAddr   string // Prometheus /metrics listen address ("" disables)

	// PEL reclamation
	PELIntervalS int
	PELMinIdleMs int64

	// ── FNO Order Execution ──
	LiveOrders     bool   // true = place real orders, false = dry-run (log only)
	OrderStream    bool   // follow Angel's order-status socket for faster fills (live only)
	CallFNOToken   string // static CALL token for the executor's contract fallback (empty = none)
	CallFNOSymbol  string // trading symbol (e.g. "NIFTY05MAR2523000CE")
	PutFNOToken    string // static PUT token for the executor's contract fallback (empty = none)
	PutFNOSymbol   string // trading symbol (e.g. "NIFTY05MAR2523000PE")
	FNOExchange    string // exchange ("NFO")
	FNOOrderType   string // "MARKET" or "LIMIT"
	FNOProductType string // "CARRYFORWARD" or "INTRADAY"

	// Real-order gates (see orderexec.Config).
	LiveStrategies      []string // strategies allowed to send real orders
	LiveLots            int64    // lots per real entry
	FreezeQty           int64    // exchange freeze quantity, units
	LiveMaxDayLossPaise int64    // block real entries at this daily loss; 0 = off
	// LiveMaxDayLossTotalPaise blocks real entries once all live strategies
	// together (one broker account) lose this much today; 0 = off.
	LiveMaxDayLossTotalPaise int64
	GTTStopLossPaise         int64  // GTT stop distance below entry; 0 = no SL GTT
	GTTTargetBps             int64  // GTT target above entry in bps; 0 = no target GTT
	OrderJournalPath         string // SQLite order journal; real entries need it when live
	PNLDBPath                string // SQLite closed-trade ledger (pnlstore); "" = off
	ProtectionMode           string // "sl" resting stop order (default) or "gtt"
	ExitModifiesStop         bool   // STRAT_EXIT_MODIFY_STOP: exit = modify the resting stop (default on)
	ExecMode                 string // "chase" marketable LIMIT (default) or "market"
	ChaseTicks               int64  // ticks through the touch
	ChaseReprices            int    // re-prices before BUY cancel / SELL→MARKET
	ChaseMaxBps              int64  // max BUY chase above first price
	MarginBufferPct          int64  // margin pre-check buffer %; negative = off

	// ── Angel One SmartAPI ──
	AngelAPIKey   string
	AngelClientID string
	AngelPassword string
	AngelTOTP     string

	// ── Signal-Time Option Automation ──
	// ── Entry quality checks (need the option chain; env names keep their
	// historical STRAT_RANGE_ prefix). 0 = off.
	RangeDeltaGuard   bool    // run entryQualityCheck on bought options; refuse if greeks unavailable
	RangeMinLiquidity int64   // min max(volume, OI) of any contract traded
	RangeMaxBuyIV     float64 // max IV % for a bought option
	RangeCostMultiple int64   // expected option gain at target ≥ this × round-trip slippage

	// ── TELEGRAM_SIGNAL: option calls from a Telegram group (cmd:tgsignal) ──
	TGEnabled bool
	// TGEvents reads calls and follow-ups from one ordered stream
	// (STRAT_TG_EVENTS, default on; off = the two older streams).
	TGEvents    bool
	TGTargetPct int64 // fixed premium target above entry, % (0 = none; the ladder manages profit)
	// TGLadderTrailPct trails the stop this % below the best premium once
	// past the caller's last target (T1 → cost, T[i] → T[i-1] before). 0 = off.
	TGLadderTrailPct int64
	TGMaxChasePct    int64 // refuse an entry this % above the call's trigger (TGEntryCapPaise 0 only)
	// TGEntryCapPaise: buy with one exchange order capped at trigger + this
	// (STRAT_TG_ENTRY_CAP_PAISE, default 1000 = ₹10; 0 = old software trigger
	// and chased order).
	TGEntryCapPaise int64
	// TGEntryCapByIndex is the cap per option underlying in premium paise
	// (STRAT_TG_ENTRY_CAP_POINTS, premium points, default
	// NIFTY=5,SENSEX=10,BANKNIFTY=10); others use TGEntryCapPaise. On the
	// caller's Active a premium above entry + cap is not traded.
	TGEntryCapByIndex map[string]int64
	// TGTrail: a Telegram trade's stop follows the best premium at the
	// trade's own distance (entry − stop) from entry, never down
	// (STRAT_TG_TRAIL, default on). TGTrailStepPaise is the smallest raise
	// (STRAT_TG_TRAIL_STEP_POINTS, default 1).
	TGTrail          bool
	TGTrailStepPaise int64
	// TGBreakevenByIndex: the trail's stop goes to entry + ₹0.50 once the
	// best premium is this far above entry (STRAT_TG_BREAKEVEN_POINTS,
	// premium points, default NIFTY=5,SENSEX=10,BANKNIFTY=10; off = none).
	// TGTrailLockPct is the trail distance after that, in % of the trade's
	// distance (STRAT_TG_TRAIL_LOCK_PCT, default 50).
	TGBreakevenByIndex map[string]int64
	TGTrailLockPct     int64
	// TGConfirmAll makes every Telegram channel wait for the caller's
	// confirmation ("Active" or a price post) before buying, whatever its
	// wait-for-Active setting (STRAT_TG_CONFIRM_ALL, default on).
	TGConfirmAll bool
	TGArmMin     int // minutes a call waits for its trigger
	// TGTurnWatch (STRAT_TG_TURN_WATCH, default on): a range call buys on the
	// down→base→up turn, not the first touch of the range.
	TGTurnWatch bool
	// TGTurnWindow (STRAT_TG_TURN_WINDOW, default 10m): how long the turn-up
	// watch looks for the turn before dropping the call.
	TGTurnWindow time.Duration
	// TGTurnLookback (STRAT_TG_TURN_LOOKBACK, default 10): prior 1m closes
	// read at arm to judge the previous move (reserved for the history seed).
	TGTurnLookback int
	// TGMaxStrikeGapPct refuses a call whose strike is this % from spot;
	// TGMaxPriceGapPct one whose entry is this % from the live premium.
	TGMaxStrikeGapPct int64
	TGMaxPriceGapPct  int64
	// TGCallTargets trades the call's targets (STRAT_TG_CALL_TARGETS,
	// default on): TGT1ExitLots of TGLots are sold at T1, the rest at the
	// last target. Paper only: a real position exits whole.
	TGCallTargets bool
	TGLots        int64 // STRAT_TG_LOTS, default 3
	TGT1ExitLots  int64 // STRAT_TG_T1_EXIT_LOTS, default 2
	// TGExitAllAtT1 (STRAT_TG_EXIT_ALL_AT_T1, default on): paper and real
	// trades sell everything at the first target.
	TGExitAllAtT1 bool
	// TGTargetHold (STRAT_TG_TARGET_HOLD, default 3s, 0 = off): a call
	// armed on the regex with default targets does not exit at a target
	// for this long after publish, so the LLM's targets can come first.
	TGTargetHold time.Duration
	// TGDefaultTargetLots (STRAT_TG_DEFAULT_TARGET_LOTS, default 1): paper
	// lots of a trade whose call gave no target.
	TGDefaultTargetLots int64
	// TGLotsByIndex (STRAT_TG_LOTS_BY_INDEX, default NIFTY=1): paper lots
	// per underlying, over TGLots and TGDefaultTargetLots.
	TGLotsByIndex map[string]int64
	// TGChannels gives a Telegram chat its own strategy (one trade per
	// channel): chat id → name starting with TG_. Other chats trade as
	// TELEGRAM_SIGNAL. STRAT_TG_CHANNELS=4340040418=TG_VIKASH,…
	TGChannels map[int64]string
	// TGWaitActive names the Telegram strategies that buy only when the
	// caller confirms the call (an "Active" reply, or a price post at the
	// entry, read by tgsignal's trade context), not on price.
	// STRAT_TG_WAIT_ACTIVE=TELEGRAM_SIGNAL,TG_VIKASH,TG_TCI
	TGWaitActive []string

	// ExitWatchAuto: strategies exitwatch's exit requests may close
	// (cmd:exitwatch:exit). NIFTY50_FNO is always refused.
	ExitWatchAuto []string
	// Unified exit layer (internal/exitpolicy): per-strategy policy file
	// and the SQLite file its decisions are recorded to ("" = off).
	ExitPolicyFile string
	ExitPolicyDB   string

	// EntryChainMaxAge: an entry uses the cached option chain only; older
	// than this refuses the entry and starts a background refresh.
	EntryChainMaxAge time.Duration

	PaperSlippageBps      int64 // paper fills cross the spread: LTP ± max(LTP×bps/10000, min)
	PaperSlippageMinPaise int64
	WarmupDays            int    // calendar days of 1m history replayed at startup
	SQLitePath            string // candle store for warmup
}

// LoadConfig reads configuration from environment variables.
func LoadConfig() Config {
	cfg := Config{
		RedisAddr:         config.GetEnv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:     config.GetEnv("REDIS_PASSWORD", ""),
		ConsumerGroup:     config.GetEnv("STRAT_CONSUMER_GROUP", "stratengine"),
		ConsumerName:      config.GetEnv("STRAT_CONSUMER_NAME", "strat-1"),
		SnapshotKey:       config.GetEnv("STRAT_SNAPSHOT_KEY", "snapshot:stratengine"),
		SnapshotIntervalS: config.GetEnvInt("STRAT_SNAPSHOT_INTERVAL_S", 30),
		JournalPath:       config.GetEnv("STRAT_JOURNAL_PATH", "data/signals.db"),
		Qty:               int64(config.GetEnvInt("STRAT_QTY", 1)),
		NotifyWebhook:     config.GetEnv("STRAT_NOTIFY_WEBHOOK", ""),
		KillSwitch:        config.GetEnvBool("STRAT_KILL_SWITCH", false),
		MetricsAddr:       config.GetEnv("STRAT_METRICS_ADDR", ":9096"),
		PELIntervalS:      config.GetEnvInt("STRAT_PEL_INTERVAL_S", 60),
		PELMinIdleMs:      config.GetEnvInt64("STRAT_PEL_MIN_IDLE_MS", 30000),

		// FNO
		LiveOrders:     config.GetEnvBool("STRAT_LIVE_ORDERS", false),
		OrderStream:    config.GetEnvBool("STRAT_ORDER_WS", true),
		CallFNOToken:   config.GetEnv("STRAT_CALL_FNO_TOKEN", ""),
		CallFNOSymbol:  config.GetEnv("STRAT_CALL_FNO_SYMBOL", ""),
		PutFNOToken:    config.GetEnv("STRAT_PUT_FNO_TOKEN", ""),
		PutFNOSymbol:   config.GetEnv("STRAT_PUT_FNO_SYMBOL", ""),
		FNOExchange:    config.GetEnv("STRAT_FNO_EXCHANGE", "NFO"),
		FNOOrderType:   config.GetEnv("STRAT_FNO_ORDER_TYPE", "MARKET"),
		FNOProductType: config.GetEnv("STRAT_FNO_PRODUCT_TYPE", "CARRYFORWARD"),

		LiveStrategies:           splitList(config.GetEnv("STRAT_LIVE_STRATEGIES", "NIFTY50_FNO")),
		LiveLots:                 config.GetEnvInt64("STRAT_LIVE_LOTS", 1),
		FreezeQty:                config.GetEnvInt64("STRAT_FREEZE_QTY", 1800),
		LiveMaxDayLossPaise:      config.GetEnvInt64("STRAT_LIVE_MAX_DAY_LOSS_PAISE", 200000),
		LiveMaxDayLossTotalPaise: config.GetEnvInt64("STRAT_LIVE_MAX_DAY_LOSS_TOTAL_PAISE", 0),
		GTTStopLossPaise:         config.GetEnvInt64("STRAT_GTT_SL_PAISE", 1000),
		GTTTargetBps:             config.GetEnvInt64("STRAT_GTT_TARGET_BPS", 0),
		OrderJournalPath:         config.GetEnv("STRAT_ORDER_JOURNAL_PATH", "data/orders.db"),
		PNLDBPath:                config.GetEnv("STRAT_PNL_DB_PATH", "data/pnl.db"),
		ProtectionMode:           config.GetEnv("STRAT_PROTECTION", "sl"),
		ExitModifiesStop:         config.GetEnvBool("STRAT_EXIT_MODIFY_STOP", true),
		ExecMode:                 config.GetEnv("STRAT_EXEC_MODE", "chase"),
		ChaseTicks:               config.GetEnvInt64("STRAT_CHASE_TICKS", 2),
		ChaseReprices:            config.GetEnvInt("STRAT_CHASE_REPRICES", 3),
		ChaseMaxBps:              config.GetEnvInt64("STRAT_CHASE_MAX_BPS", 300),
		MarginBufferPct:          config.GetEnvInt64("STRAT_MARGIN_BUFFER_PCT", 10),

		// Angel One
		AngelAPIKey:   config.GetEnv("ANGEL_API_KEY", ""),
		AngelClientID: config.GetEnv("ANGEL_CLIENT_CODE", ""),
		AngelPassword: config.GetEnv("ANGEL_PASSWORD", ""),
		AngelTOTP:     config.GetEnv("ANGEL_TOTP_SECRET", ""),

		// Entry quality checks
		RangeDeltaGuard:       config.GetEnvBool("STRAT_RANGE_DELTA_GUARD", true),
		RangeMinLiquidity:     config.GetEnvInt64("STRAT_RANGE_MIN_LIQUIDITY", 5000),
		RangeMaxBuyIV:         getEnvFloat("STRAT_RANGE_MAX_BUY_IV", 25),
		RangeCostMultiple:     config.GetEnvInt64("STRAT_RANGE_COST_MULTIPLE", 3),
		TGEnabled:             config.GetEnvBool("STRAT_TG_ENABLED", false),
		TGChannels:            parseTGChannels(config.GetEnv("STRAT_TG_CHANNELS", "")),
		TGWaitActive:          splitList(strings.ToUpper(config.GetEnv("STRAT_TG_WAIT_ACTIVE", ""))),
		TGTargetPct:           config.GetEnvInt64("STRAT_TG_TARGET_PCT", 0),
		TGLadderTrailPct:      config.GetEnvInt64("STRAT_TG_LADDER_TRAIL_PCT", 10),
		TGMaxChasePct:         config.GetEnvInt64("STRAT_TG_MAX_CHASE_PCT", 5),
		TGEntryCapPaise:       config.GetEnvInt64("STRAT_TG_ENTRY_CAP_PAISE", 1000),
		TGEntryCapByIndex:     parseCapPoints(config.GetEnv("STRAT_TG_ENTRY_CAP_POINTS", defaultTGCapPoints)),
		TGConfirmAll:          config.GetEnvBool("STRAT_TG_CONFIRM_ALL", true),
		TGTrail:               config.GetEnvBool("STRAT_TG_TRAIL", true),
		TGTrailStepPaise:      trailStepPaise(config.GetEnv("STRAT_TG_TRAIL_STEP_POINTS", "1")),
		TGBreakevenByIndex:    parsePointsByIndex("STRAT_TG_BREAKEVEN_POINTS", config.GetEnv("STRAT_TG_BREAKEVEN_POINTS", defaultTGBreakevenPoints), defaultTGBreakevenPoints),
		TGTrailLockPct:        config.GetEnvInt64("STRAT_TG_TRAIL_LOCK_PCT", 50),
		TGArmMin:              config.GetEnvInt("STRAT_TG_ARM_MIN", 30),
		TGEvents:              config.GetEnvBool("STRAT_TG_EVENTS", true),
		TGTurnWatch:           config.GetEnvBool("STRAT_TG_TURN_WATCH", true),
		TGTurnWindow:          getEnvDuration("STRAT_TG_TURN_WINDOW", 10*time.Minute),
		TGTurnLookback:        config.GetEnvInt("STRAT_TG_TURN_LOOKBACK", 10),
		TGMaxStrikeGapPct:     config.GetEnvInt64("STRAT_TG_MAX_STRIKE_GAP_PCT", 3),
		TGMaxPriceGapPct:      config.GetEnvInt64("STRAT_TG_MAX_PRICE_GAP_PCT", 40),
		TGCallTargets:         config.GetEnvBool("STRAT_TG_CALL_TARGETS", true),
		TGLots:                config.GetEnvInt64("STRAT_TG_LOTS", 3),
		TGT1ExitLots:          config.GetEnvInt64("STRAT_TG_T1_EXIT_LOTS", 2),
		TGExitAllAtT1:         config.GetEnvBool("STRAT_TG_EXIT_ALL_AT_T1", true),
		TGTargetHold:          getEnvDuration("STRAT_TG_TARGET_HOLD", 3*time.Second),
		TGDefaultTargetLots:   config.GetEnvInt64("STRAT_TG_DEFAULT_TARGET_LOTS", 1),
		TGLotsByIndex:         parseLotsByIndex(config.GetEnv("STRAT_TG_LOTS_BY_INDEX", defaultTGLotsByIndex)),
		ExitWatchAuto:         splitList(config.GetEnv("STRAT_EXITWATCH_AUTO", "")),
		ExitPolicyFile:        config.GetEnv("STRAT_EXITPOLICY_FILE", "config/exitpolicy.json"),
		ExitPolicyDB:          config.GetEnv("STRAT_EXITPOLICY_DB", "data/exitpolicy.db"),
		EntryChainMaxAge:      getEnvDuration("STRAT_ENTRY_CHAIN_MAX_AGE", defaultEntryChainMaxAge),
		PaperSlippageBps:      config.GetEnvInt64("STRAT_PAPER_SLIPPAGE_BPS", 50),
		PaperSlippageMinPaise: config.GetEnvInt64("STRAT_PAPER_SLIPPAGE_MIN_PAISE", 50),
		WarmupDays:            config.GetEnvInt("STRAT_RANGE_WARMUP_DAYS", 5),
		SQLitePath:            config.GetEnv("SQLITE_PATH", "data/candles.db"),
	}

	// Parse token keys
	if tokens := config.IndexKeys(); tokens != "" {
		for _, t := range strings.Split(tokens, ",") {
			t = strings.TrimSpace(t)
			if t != "" {
				cfg.SubscribeTokenKeys = append(cfg.SubscribeTokenKeys, t)
			}
		}
	}

	return cfg
}

// Validate checks the config for logical consistency.
func (c *Config) Validate() error {
	if c.LiveOrders {
		if c.AngelAPIKey == "" || c.AngelClientID == "" || c.AngelPassword == "" || c.AngelTOTP == "" {
			return fmt.Errorf("STRAT_LIVE_ORDERS=true requires all Angel One credentials (ANGEL_API_KEY, ANGEL_CLIENT_CODE, ANGEL_PASSWORD, ANGEL_TOTP_SECRET)")
		}
	}
	if len(c.SubscribeTokenKeys) == 0 {
		return fmt.Errorf("no index to subscribe (INDEX_TOKEN)")
	}
	return nil
}

func getEnvFloat(key string, def float64) float64 {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return def
}

func getEnvDuration(key string, def time.Duration) time.Duration {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}

// splitList splits a comma-separated env value, dropping blanks.
func splitList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// defaultTGCapPoints is the Telegram entry cap per option underlying, in
// premium points above the call's entry.
const defaultTGCapPoints = "NIFTY=5,SENSEX=10,BANKNIFTY=10"

// defaultTGBreakevenPoints: premium points above entry that move a
// Telegram trade's stop to breakeven.
const defaultTGBreakevenPoints = "NIFTY=5,SENSEX=10,BANKNIFTY=10"

// parseCapPoints reads STRAT_TG_ENTRY_CAP_POINTS (see parsePointsByIndex).
func parseCapPoints(v string) map[string]int64 {
	return parsePointsByIndex("STRAT_TG_ENTRY_CAP_POINTS", v, defaultTGCapPoints)
}

// parsePointsByIndex reads "NIFTY=5,SENSEX=10" (premium points, whole or
// decimal) into paise per underlying. "off" or empty = none. A bad value
// logs and falls back to def.
func parsePointsByIndex(env, v, def string) map[string]int64 {
	out := map[string]int64{}
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, "off") {
		return out
	}
	for _, item := range splitList(v) {
		k, n, ok := strings.Cut(item, "=")
		k = strings.ToUpper(strings.TrimSpace(k))
		paise, err := pointsToPaise(strings.TrimSpace(n))
		if !ok || k == "" || err != nil || paise <= 0 {
			log.Printf("[stratengine] %s: bad entry %q (want INDEX=points), using %s", env, item, def)
			return parsePointsByIndex(env, def, def)
		}
		out[k] = paise
	}
	return out
}

// trailStepPaise reads STRAT_TG_TRAIL_STEP_POINTS; a bad value is 1 point.
func trailStepPaise(v string) int64 {
	p, err := pointsToPaise(strings.TrimSpace(v))
	if err != nil || p < 0 {
		log.Printf("[stratengine] STRAT_TG_TRAIL_STEP_POINTS: bad value %q, using 1", v)
		return 100
	}
	return p
}

// defaultTGLotsByIndex: NIFTY Telegram trades buy one lot (sold at T1).
const defaultTGLotsByIndex = "NIFTY=1"

// parseLotsByIndex reads "NIFTY=1,SENSEX=3" (whole lots above 0). "off" or
// empty = none. A bad value logs and falls back to defaultTGLotsByIndex.
func parseLotsByIndex(v string) map[string]int64 {
	out := map[string]int64{}
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, "off") {
		return out
	}
	for _, item := range splitList(v) {
		k, n, ok := strings.Cut(item, "=")
		k = strings.ToUpper(strings.TrimSpace(k))
		lots, err := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		if !ok || k == "" || err != nil || lots <= 0 {
			log.Printf("[stratengine] STRAT_TG_LOTS_BY_INDEX: bad entry %q (want INDEX=lots), using %s", item, defaultTGLotsByIndex)
			return parseLotsByIndex(defaultTGLotsByIndex)
		}
		out[k] = lots
	}
	return out
}

// pointsToPaise turns "5" or "7.5" premium points into paise, without a
// float.
func pointsToPaise(s string) (int64, error) {
	whole, frac, _ := strings.Cut(s, ".")
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return 0, err
	}
	if len(frac) > 2 {
		return 0, fmt.Errorf("more than 2 decimals in %q", s)
	}
	f := int64(0)
	if frac != "" {
		if f, err = strconv.ParseInt((frac + "0")[:2], 10, 64); err != nil {
			return 0, err
		}
	}
	return w*100 + f, nil
}

// parseTGChannels reads "chat=NAME,chat=NAME". Chat ids may be Bot API
// style ("-100…"). Entries with a bad id or a name not starting with TG_
// are skipped with a log line.
func parseTGChannels(v string) map[int64]string {
	out := make(map[int64]string)
	for _, item := range splitList(v) {
		id, name, ok := strings.Cut(item, "=")
		name = strings.ToUpper(strings.TrimSpace(name))
		id = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(id), "-100"), "-")
		chat, err := strconv.ParseInt(id, 10, 64)
		if !ok || err != nil || chat <= 0 || !strings.HasPrefix(name, "TG_") || len(name) <= len("TG_") {
			log.Printf("[stratengine] STRAT_TG_CHANNELS: skipped %q (want chat=TG_NAME)", item)
			continue
		}
		out[chat] = name
	}
	return out
}
