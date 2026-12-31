package model

import "time"

// Signal represents a trading signal emitted by a strategy.
type Signal struct {
	StrategyName  string       `json:"strategy_name"`
	Action        Action       `json:"action"` // BUY, SELL, EXIT
	Side          PositionSide `json:"side"`   // CALL, PUT, NONE
	ReverseTo     PositionSide `json:"reverse_to,omitempty"`
	Token         string       `json:"token"`
	Exchange      string       `json:"exchange"`
	Qty           int64        `json:"qty"`
	Price         int64        `json:"price"`                  // FNO LTP at signal time (paise)
	EntryFNOPrice int64        `json:"entry_fno_price"`        // FNO option price at entry (paise, set on exit signals)
	MarketState   string       `json:"market_state,omitempty"` // trending/sideways/choppy/range
	Reason        string       `json:"reason"`
	// Warnings are situation flags on an entry that was still taken
	// (NIFTY50_SR: day_extreme, sideways).
	Warnings []string `json:"warnings,omitempty"`

	// ── Multi-leg (paper-only) ──
	// A strategy emits one basket signal with Legs; stratengine resolves
	// each strike and fans it out into one executor signal per leg with
	// Leg/FNOToken/Short set. The executor keeps leg positions apart
	// (strategy|side|leg) and never sends them to the broker.
	Legs      []LegSpec `json:"legs,omitempty"`
	Leg       string    `json:"leg,omitempty"`        // leg id, e.g. SHORT_CE
	FNOToken  string    `json:"fno_token,omitempty"`  // option token of this leg
	FNOSymbol string    `json:"fno_symbol,omitempty"` // option symbol of this leg
	Strike    int64     `json:"strike,omitempty"`     // strike in index points
	Short     bool      `json:"short,omitempty"`      // leg is sold to open

	// Pick/PickAlt recorded which strike picker chose the traded contract.
	// Unused since the SR strike picker was removed; kept for the signal
	// journal's column layout. Display only.
	Pick    string `json:"pick,omitempty"`
	PickAlt string `json:"pick_alt,omitempty"`

	// TargetMove is the index move (paise) from entry to target, so the
	// engine can check the expected option gain covers trading costs.
	TargetMove int64 `json:"target_move,omitempty"`

	// SameDayExpiry asks for today's expiry contract (gamma blast); every
	// other strategy trades the nearest expiry after today.
	SameDayExpiry bool `json:"same_day_expiry,omitempty"`

	// SignalTS is the market time of the data that produced the signal:
	// the close of the candle, or the tick's canonical time. The engine
	// stamps it; it makes a real entry's order identity deterministic, so
	// a replayed signal is recognised instead of sent twice. Zero when
	// unknown (injected signals).
	SignalTS time.Time `json:"signal_ts,omitempty"`

	// ── Exchange-side entry (real BUY only; 0 = the executor prices it) ──
	// EntryLimitPaise is the highest price the entry may fill at: the
	// order rests at the exchange at this LIMIT and is never chased above
	// it. EntryTriggerPaise, when above the LTP at send time, makes it a
	// STOPLOSS_LIMIT BUY that the exchange fires at the trigger. A resting
	// entry still unfilled at EntryExpiresAt is cancelled.
	EntryTriggerPaise int64     `json:"entry_trigger_paise,omitempty"`
	EntryLimitPaise   int64     `json:"entry_limit_paise,omitempty"`
	EntryExpiresAt    time.Time `json:"entry_expires_at,omitempty"`

	// ── Exit levels (Telegram trades) ──
	// StopPaise / TargetPaise on a BUY: the stop the exchange stop order
	// rests at and the target it switches to near it (0 = the executor's
	// defaults). On an EXIT made because a level was hit, ExitAtPaise is
	// that level and ExitKind "stop" or "target": a paper exit fills
	// there, as the resting order would.
	StopPaise   int64  `json:"stop_paise,omitempty"`
	TargetPaise int64  `json:"target_paise,omitempty"`
	ExitAtPaise int64  `json:"exit_at_paise,omitempty"`
	ExitKind    string `json:"exit_kind,omitempty"`

	// ── Lots (paper only) ──
	// Lots sizes a paper BUY in lots of its contract (0 = the configured
	// paper size). ExitLots on an EXIT sells only that many lots and keeps
	// the rest open (0 = everything held). A real position ignores both:
	// a real BUY is sized by the dashboard lots and a partial exit of a real
	// position is not sent.
	Lots     int64 `json:"lots,omitempty"`
	ExitLots int64 `json:"exit_lots,omitempty"`

	// CallKey is the Telegram call this signal trades (TGSignal.Key).
	CallKey string `json:"call_key,omitempty"`

	// BookOnly closes a position in stratengine's book, journal and
	// dashboard without an order: the entry it closes never filled.
	BookOnly bool `json:"-"`

	// EmittedAt is the local time the engine emitted the signal (wall
	// clock), for the signal → order latency (orderpath_stage_ms).
	EmittedAt time.Time `json:"emitted_at,omitempty"`

	// TriggerAt is when tgsignal received the Telegram post that caused this
	// signal (a caller's Active, or a call that buys at once); TriggerLagMS
	// is that post's Telegram send → receive lag (model.TGRecvLagMS). Zero =
	// unknown (price-triggered buys, other strategies). Timing display only.
	TriggerAt    time.Time `json:"trigger_at,omitzero"`
	TriggerLagMS int64     `json:"trigger_lag_ms,omitempty"`
}

// LegSpec is one option leg of a basket signal.
type LegSpec struct {
	Leg        string `json:"leg"`
	Strike     int64  `json:"strike"`      // index points, e.g. 24200
	OptionType string `json:"option_type"` // CE or PE
	Short      bool   `json:"short"`
	Token      string `json:"token,omitempty"`  // filled by stratengine
	Symbol     string `json:"symbol,omitempty"` // filled by stratengine
}

// Side returns the position side a leg trades (CE → CALL, PE → PUT).
func (l LegSpec) Side() PositionSide {
	if l.OptionType == "PE" {
		return SidePut
	}
	return SideCall
}

// Action represents a trading action.
type Action string

const (
	ActionBuy  Action = "BUY"
	ActionSell Action = "SELL"
	ActionExit Action = "EXIT"
	// ActionPartialExit is how an EXIT with ExitLots is journaled and
	// shown: the position stays open. Never sent to the executor.
	ActionPartialExit Action = "PARTIAL_EXIT"
	// ActionWatchBuy is entry advice: stratengine publishes it and never
	// places an order or opens a position for it.
	ActionWatchBuy Action = "WATCH_BUY"
)

// PositionSide represents which option leg is active.
type PositionSide string

const (
	SideNone PositionSide = "NONE"
	SideCall PositionSide = "CALL"
	SidePut  PositionSide = "PUT"
)
