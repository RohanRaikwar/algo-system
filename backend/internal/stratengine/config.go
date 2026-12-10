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
	CallFNOToken   string // Angel One symbol token for CALL option (empty = dynamic strikes only)
	CallFNOSymbol  string // trading symbol (e.g. "NIFTY05MAR2523000CE")
	PutFNOToken    string // Angel One symbol token for PUT option  (empty = dynamic strikes only)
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

	// ── Dynamic Strike Selection ──
	DynamicStrikes bool // true = auto-resolve ATM CE/PE at market open

	// ── End of day ──
	EODExitTime string // "HH:MM" IST: auto-exit all positions and stop entries (default 15:15)

	// ── Signal-Time Option Automation ──
	// ── Entry quality checks (need the option chain; env names keep their
	// historical STRAT_RANGE_ prefix). 0 = off.
	RangeDeltaGuard   bool    // run entryQualityCheck on bought options; refuse if greeks unavailable
	RangeMinLiquidity int64   // min max(volume, OI) of any contract traded
	RangeMaxBuyIV     float64 // max IV % for a bought option
	RangeCostMultiple int64   // expected option gain at target ≥ this × round-trip slippage

	// ── TELEGRAM_SIGNAL: option calls from a Telegram group (cmd:tgsignal) ──
	TGEnabled   bool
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
	// TGTargetEarlyPaise (STRAT_TG_TARGET_EARLY_PAISE, default 200 = ₹2):
	// a target sells this much below the target price.
	TGTargetEarlyPaise int64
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

	// ── NIFTY50_SR: regime-aware support/resistance, paper only. Off by
	// default since Nov 26 2026 (Telegram only); STRAT_SR_ENABLED=true turns
	// it and SENSEX_SR/BANKNIFTY_SR back on. ──
	SREnabled       bool
	SRMaxDayLossPts int64   // stop entries after this many index paise lost today, 0 = off
	SRDeltaMin      float64 // bought strike |delta| band, from the live chain
	SRDeltaMax      float64
	// SR strike selection (old path and option picker): theta over
	// PickHoldMinutes ≤ this % of |delta| × target move, 0 = off.
	// SRViewTargetMove (index paise) is the target for the live strike
	// view, which has no signal.
	SRThetaMaxGainPct float64
	SRViewTargetMove  int64
	SRMaxGamma        float64 // gamma cap within SRGammaDTE days of expiry, 0 = off
	SRGammaDTE        int
	SRMinDTE          int // buy the nearest expiry at least this many days out (2 = Monday skips Tuesday)
	// SR day extreme: no CALL at ≥ SRDayExtremePct % of today's range after
	// SRDayRunPts (paise) up from the low; SRDayExtremePuts mirrors it.
	SRDayExtremePct  int64
	SRDayRunPts      int64
	SRDayExtremePuts bool
	SRDayExtremeFrom int // IST minute the day-extreme check starts
	// SR sideways box: no pullback/retest entry while the last SRBoxBars
	// 5m bars span ≤ SRBoxATRPct % of the 15m ATR. 0 = off.
	SRBoxBars   int
	SRBoxATRPct int64
	SRGateMode  string // warn (default: flag the entry) | block
	// SR liquidity sweep (warning only): a 1m wick ≥ SRSweepMinWickPts
	// (paise) through a key level that closes back inside. 0 = off.
	SRSweepMinWickPts  int64
	SRSweepCooldownMin int
	SRSweepWarnMin     int
	FNOTargetPct       int64 // paper premium target above entry, % (0 = none)
	// SR support stop: at breakeven the stop goes under the nearest strong
	// support (≥ SRSupportStopTouches touches) by SRSupportStopZonePts
	// instead of to entry. off | breakeven | trail.
	SRSupportStopMode    string
	SRSupportStopTouches int
	SRSupportStopZonePts int64 // paise
	// SR entry advice (WATCH_BUY, signal only, never an order): fast-EMA
	// pullback and break continuation on strong-trend days.
	SRAdvicePullFastEMA   bool
	SRAdviceContinueMin   int
	SRAdviceMaxRiskATRPct int64
	SRStrongTrendADX      float64

	// ExitWatchAuto: strategies exitwatch's exit requests may close
	// (cmd:exitwatch:exit). NIFTY50_FNO is always refused.
	ExitWatchAuto []string
	// Unified exit layer (internal/exitpolicy): per-strategy policy file
	// and the SQLite file its decisions are recorded to ("" = off).
	ExitPolicyFile string
	ExitPolicyDB   string

	// ── Global option picker (internal/optionpicker) ──
	PickerMode       string        // off | shadow (log decisions only) | on (picker chooses the contract)
	PickMaxSpreadPct float64       // (ask−bid)/mid × 100 ceiling
	PickMaxQuoteAge  time.Duration // bid/ask older than this is not tradable
	PickMaxChainAge  time.Duration // greeks snapshot older than this refuses selection

	// EntryChainMaxAge: an entry uses the cached option chain only; older
	// than this refuses the entry and starts a background refresh.
	EntryChainMaxAge time.Duration
	PickRank         string  // delta (closest to band middle) | return (highest expected return on premium)
	PickHoldMinutes  float64 // real trade hold (1–5h, mostly 3–4h): theta rule and return rank decay term

	PaperSlippageBps      int64 // paper fills cross the spread: LTP ± max(LTP×bps/10000, min)
	PaperSlippageMinPaise int64
	WarmupDays            int    // calendar days of 1m history replayed at startup
	SQLitePath            string // candle store for warmup

	OptionAutomation bool   // true = choose expiry/strike per BUY signal using greeks
	OptionHoldType   string // intraday / carry
	ExpectedIVMove   string // rise / neutral / fall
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

		// Dynamic strikes
		DynamicStrikes: config.GetEnvBool("STRAT_DYNAMIC_STRIKES", false),
		EODExitTime:    config.GetEnv("STRAT_EOD_EXIT_TIME", "15:15"),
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
		TGMaxStrikeGapPct:     config.GetEnvInt64("STRAT_TG_MAX_STRIKE_GAP_PCT", 3),
		TGMaxPriceGapPct:      config.GetEnvInt64("STRAT_TG_MAX_PRICE_GAP_PCT", 40),
		TGCallTargets:         config.GetEnvBool("STRAT_TG_CALL_TARGETS", true),
		TGLots:                config.GetEnvInt64("STRAT_TG_LOTS", 3),
		TGT1ExitLots:          config.GetEnvInt64("STRAT_TG_T1_EXIT_LOTS", 2),
		TGExitAllAtT1:         config.GetEnvBool("STRAT_TG_EXIT_ALL_AT_T1", true),
		TGTargetEarlyPaise:    config.GetEnvInt64("STRAT_TG_TARGET_EARLY_PAISE", 200),
		TGTargetHold:          getEnvDuration("STRAT_TG_TARGET_HOLD", 3*time.Second),
		TGDefaultTargetLots:   config.GetEnvInt64("STRAT_TG_DEFAULT_TARGET_LOTS", 1),
		TGLotsByIndex:         parseLotsByIndex(config.GetEnv("STRAT_TG_LOTS_BY_INDEX", defaultTGLotsByIndex)),
		SREnabled:             config.GetEnvBool("STRAT_SR_ENABLED", false),
		SRMaxDayLossPts:       config.GetEnvInt64("STRAT_SR_MAX_DAY_LOSS_PAISE", 6000),
		SRDeltaMin:            getEnvFloat("STRAT_SR_DELTA_MIN", 0.45),
		SRDeltaMax:            getEnvFloat("STRAT_SR_DELTA_MAX", 0.60),
		SRThetaMaxGainPct:     getEnvFloat("STRAT_SR_THETA_MAX_GAIN_PCT", 25),
		SRViewTargetMove:      config.GetEnvInt64("STRAT_SR_VIEW_TARGET_PAISE", 3000),
		SRMaxGamma:            getEnvFloat("STRAT_SR_MAX_GAMMA", 0.005),
		SRGammaDTE:            config.GetEnvInt("STRAT_SR_GAMMA_DTE", 1),
		SRMinDTE:              config.GetEnvInt("STRAT_SR_MIN_DTE", 2),
		SRDayExtremePct:       config.GetEnvInt64("STRAT_SR_DAY_EXTREME_PCT", 80),
		SRDayRunPts:           config.GetEnvInt64("STRAT_SR_DAY_RUN_PAISE", 6000),
		SRDayExtremePuts:      config.GetEnvBool("STRAT_SR_DAY_EXTREME_PUTS", false),
		SRDayExtremeFrom:      config.GetEnvInt("STRAT_SR_DAY_EXTREME_FROM_MIN", 10*60+30),
		SRBoxBars:             config.GetEnvInt("STRAT_SR_BOX_BARS", 6),
		SRBoxATRPct:           config.GetEnvInt64("STRAT_SR_BOX_ATR_PCT", 150),
		SRGateMode:            config.GetEnv("STRAT_SR_GATE_MODE", "warn"),
		SRSweepMinWickPts:     config.GetEnvInt64("STRAT_SR_SWEEP_MIN_WICK_PAISE", 500),
		SRSweepCooldownMin:    config.GetEnvInt("STRAT_SR_SWEEP_COOLDOWN_MIN", 15),
		SRSweepWarnMin:        config.GetEnvInt("STRAT_SR_SWEEP_WARN_MIN", 5),
		FNOTargetPct:          config.GetEnvInt64("STRAT_FNO_TARGET_PCT", 40),
		SRSupportStopMode:     config.GetEnv("STRAT_SR_SUPPORT_STOP", "breakeven"),
		SRSupportStopTouches:  config.GetEnvInt("STRAT_SR_SUPPORT_STOP_TOUCHES", 3),
		SRSupportStopZonePts:  config.GetEnvInt64("STRAT_SR_SUPPORT_STOP_ZONE_PAISE", 300),
		SRAdvicePullFastEMA:   config.GetEnvBool("STRAT_SR_ADVICE_PULL_FAST_EMA", true),
		SRAdviceContinueMin:   config.GetEnvInt("STRAT_SR_ADVICE_CONTINUE_MIN", 15),
		SRAdviceMaxRiskATRPct: config.GetEnvInt64("STRAT_SR_ADVICE_MAX_RISK_ATR_PCT", 150),
		SRStrongTrendADX:      getEnvFloat("STRAT_SR_STRONG_TREND_ADX", 30),
		ExitWatchAuto:         splitList(config.GetEnv("STRAT_EXITWATCH_AUTO", "")),
		ExitPolicyFile:        config.GetEnv("STRAT_EXITPOLICY_FILE", "config/exitpolicy.json"),
		ExitPolicyDB:          config.GetEnv("STRAT_EXITPOLICY_DB", "data/exitpolicy.db"),
		PickerMode:            config.GetEnv("STRAT_PICKER_MODE", "shadow"),
		PickMaxSpreadPct:      getEnvFloat("STRAT_PICK_MAX_SPREAD_PCT", 2),
		PickMaxQuoteAge:       getEnvDuration("STRAT_PICK_MAX_QUOTE_AGE", 3*time.Second),
		PickMaxChainAge:       getEnvDuration("STRAT_PICK_MAX_CHAIN_AGE", 2*time.Minute),
		EntryChainMaxAge:      getEnvDuration("STRAT_ENTRY_CHAIN_MAX_AGE", defaultEntryChainMaxAge),
		PickRank:              config.GetEnv("STRAT_PICK_RANK", "return"),
		PickHoldMinutes:       getEnvFloat("STRAT_PICK_HOLD_MIN", 240),
		PaperSlippageBps:      config.GetEnvInt64("STRAT_PAPER_SLIPPAGE_BPS", 50),
		PaperSlippageMinPaise: config.GetEnvInt64("STRAT_PAPER_SLIPPAGE_MIN_PAISE", 50),
		WarmupDays:            config.GetEnvInt("STRAT_RANGE_WARMUP_DAYS", 5),
		SQLitePath:            config.GetEnv("SQLITE_PATH", "data/candles.db"),
		// Signal-time option automation
		OptionAutomation: config.GetEnvBool("STRAT_OPTION_AUTOMATION", false),
		OptionHoldType:   config.GetEnv("STRAT_OPTION_HOLD_TYPE", "intraday"),
		ExpectedIVMove:   config.GetEnv("STRAT_EXPECTED_IV_MOVE", "neutral"),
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
	// DynamicStrikes works in both live and paper-trading modes.
	// In paper mode (LiveOrders=false), a standalone SmartConnect session
	// is created using Angel credentials for ATM strike resolution.
	if c.DynamicStrikes {
		if c.AngelAPIKey == "" || c.AngelClientID == "" || c.AngelPassword == "" || c.AngelTOTP == "" {
			return fmt.Errorf("STRAT_DYNAMIC_STRIKES=true requires Angel One credentials (ANGEL_API_KEY, ANGEL_CLIENT_CODE, ANGEL_PASSWORD, ANGEL_TOTP_SECRET)")
		}
	}
	if !c.DynamicStrikes && (c.CallFNOToken == "" || c.PutFNOToken == "") {
		return fmt.Errorf("STRAT_DYNAMIC_STRIKES=false requires STRAT_CALL_FNO_TOKEN and STRAT_PUT_FNO_TOKEN")
	}
	if c.OptionAutomation && !c.DynamicStrikes {
		return fmt.Errorf("STRAT_OPTION_AUTOMATION=true requires STRAT_DYNAMIC_STRIKES=true")
	}
	if c.EODExitTime != "" {
		h, m, err := parseHHMM(c.EODExitTime)
		if err != nil {
			return fmt.Errorf("STRAT_EOD_EXIT_TIME: %w", err)
		}
		if h*60+m >= eodMarketCloseHour*60+eodMarketCloseMin {
			return fmt.Errorf("STRAT_EOD_EXIT_TIME=%s must be before the 15:30 market close", c.EODExitTime)
		}
	}
	switch c.PickerMode {
	case "", "off", "shadow", "on":
	default:
		return fmt.Errorf("STRAT_PICKER_MODE=%q: want off, shadow or on", c.PickerMode)
	}
	switch c.PickRank {
	case "", "delta", "return":
	default:
		return fmt.Errorf("STRAT_PICK_RANK=%q: want delta or return", c.PickRank)
	}
	if len(c.SubscribeTokenKeys) == 0 {
		return fmt.Errorf("no index to subscribe (INDEX_TOKEN)")
	}
	return nil
}

// 15:15: after NIFTY50_SR's own time exit (15:10),
// with 15 minutes left before the 15:30 close.
const defaultEODExitHour, defaultEODExitMin = 15, 15

// parseHHMM parses a 24-hour "HH:MM" time of day.
func parseHHMM(v string) (int, int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(v))
	if err != nil {
		return 0, 0, fmt.Errorf("want HH:MM, got %q", v)
	}
	return t.Hour(), t.Minute(), nil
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
