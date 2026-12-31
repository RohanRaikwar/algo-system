package strategy

import (
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/model"
)

// TelegramSignalName is the strategy name of trades taken from Telegram
// calls. It is paper unless STRAT_LIVE_STRATEGIES names it. Channels with
// their own trade (STRAT_TG_CHANNELS) run under names starting with
// TelegramChannelPrefix, e.g. TG_VIKASH.
const (
	TelegramSignalName    = "TELEGRAM_SIGNAL"
	TelegramChannelPrefix = "TG_"
)

// IsTelegramStrategy reports whether name is a Telegram call strategy.
func IsTelegramStrategy(name string) bool {
	return name == TelegramSignalName || strings.HasPrefix(name, TelegramChannelPrefix)
}

// TelegramSignalConfig tunes TelegramSignal.
type TelegramSignalConfig struct {
	// TargetPct is our own premium target above the entry, % (0 = none).
	// With CallTargets it applies only to a call without targets.
	TargetPct int64
	// CallTargets trades the call's targets: T1ExitLots are sold at the
	// first, the rest at the last. Off = the targets only drive the stop
	// ladder.
	CallTargets bool
	// Lots is the size of each trade in lots (paper; 0 = the executor's
	// default size). T1ExitLots of them are sold at the first target; the
	// rest ride to the last target or the stop ladder. With only one
	// target, or no more lots than T1ExitLots, all exit at the first.
	Lots, T1ExitLots int64
	// ExitAllAtT1 sells the whole position at the first target, paper
	// and real: no partial exit, no ride to later targets (they still
	// drive the stop ladder). Overrides T1ExitLots.
	ExitAllAtT1 bool
	// MaxChasePct refuses an entry whose premium is already more than this
	// % above the call's trigger. Unused when EntryCapPaise is set.
	MaxChasePct int64
	// EntryCapPaise, when > 0, buys with one exchange order capped at the
	// call's trigger + this: a STOPLOSS_LIMIT BUY the exchange fires at the
	// trigger while the premium is below it, else a LIMIT at the cap that
	// rests until it fills, an exit cancels it or the arm window ends. The
	// order is never chased above the cap.
	EntryCapPaise int64
	// EntryCapByIndex is the cap per option underlying (NIFTY, SENSEX,
	// BANKNIFTY), in premium paise; an underlying not listed uses
	// EntryCapPaise. On the caller's Active a premium already above the
	// cap drops the call: no order.
	EntryCapByIndex map[string]int64
	// MaxPriceGapPct drops a call whose first seen premium is more than
	// this % away from its trigger: the call was misread or is for another
	// contract. 0 = off.
	MaxPriceGapPct int64
	// ArmFor is how long a call waits for its trigger before it is dropped.
	ArmFor time.Duration
	// LadderTrailPct is the trail distance (% below the best premium) once
	// the price is past the caller's last target. The ladder below it: T1
	// moves the stop to our entry, each later target to the one before.
	LadderTrailPct int64
	// Trail: from entry, the stop follows the best premium at the trade's
	// own distance (entry − stop), point for point, never down
	// (STRAT_TG_TRAIL).
	Trail bool
	// BreakevenByIndex: once the best premium is this far above our entry
	// (paise per underlying, STRAT_TG_BREAKEVEN_POINTS), the trail's stop
	// is at least entry + BreakevenBufferPaise, and from then on it trails
	// at TrailLockPct of the trade's distance. An underlying not listed has
	// no breakeven step. Part of the trail: off with Trail.
	BreakevenByIndex map[string]int64
	// TrailLockPct is the trail distance after breakeven, in % of the
	// trade's distance (STRAT_TG_TRAIL_LOCK_PCT, default 50); 0 or 100 =
	// the full distance.
	TrailLockPct int64
	// TrailStepPaise is the smallest trail raise (STRAT_TG_TRAIL_STEP_POINTS,
	// default 1 point).
	TrailStepPaise int64
	// WaitActive: the caller confirms each call ("Active", or a price post
	// at the entry; tgsignal sends TGActivate). A call never buys on price;
	// it buys on that confirmation, within MaxChasePct above the entry, and
	// is dropped if it does not come within ArmFor.
	WaitActive bool
	// TargetHold: a call published on the regex alone with default targets
	// (the regex read none) does not exit at a target for this long after
	// it was published, so the LLM's reading of the caller's targets
	// (set_targets) can replace the defaults first. Stops are never held.
	// 0 = off.
	TargetHold time.Duration
	// DefaultTargetLots is the size of a trade whose call gave no target
	// (default targets), paper like Lots; 0 = Lots.
	DefaultTargetLots int64
	// LotsByIndex is the trade size per underlying (the dashboard's lots per
	// trade, SetLots). It wins over Lots and DefaultTargetLots. A trade of
	// one lot cannot be split, so it sells whole at the first target.
	LotsByIndex map[string]int64
	// ChannelCapPaise is the channel's entry cap from the dashboard
	// (TGChannel.EntryCapPaise), over EntryCapByIndex; 0 = not set.
	ChannelCapPaise int64
	// NeedSL/NeedTarget: buy only calls whose stop / target the caller gave
	// (TGChannel.NeedSL, NeedTarget; telegram_levels.go).
	NeedSL     bool
	NeedTarget bool
}

// TGArm is a call waiting for its trigger, with its contract resolved.
type TGArm struct {
	Call          model.TGSignal
	IndexToken    string
	IndexExchange string
	FNOExchange   string // NFO, BFO
	FNOToken      string // bare option token
	FNOSymbol     string
	// LotSize is the contract's lot size from the instrument master (0 =
	// unknown). Qty is the signal quantity, lots × LotSize, set when the
	// call is bought; 0 = the strategy's own qty.
	LotSize int64
	Qty     int64
	ArmedAt time.Time
	Active  bool // WaitActive: the caller said "Active", buy on the next price
	// TriggerAt/TriggerLagMS: receive time and Telegram lag of the caller's
	// Active post (timing display only, see Signal.TriggerAt).
	TriggerAt    time.Time `json:"trigger_at,omitzero"`
	TriggerLagMS int64     `json:"trigger_lag_ms,omitempty"`
	Last         int64     // last premium seen (paise), 0 = none yet
	// AboveSL: a premium above the call's stop was seen. Only then is a
	// fall to the stop reported (AT_STOP_WAITING); a premium that starts
	// below the stop is a breakout call ("buy above 130, SL 122" at 99).
	// A touch of the stop never drops a waiting call.
	AboveSL bool
	Seen    bool // a premium tick was checked against the trigger
	Ticked  bool // FIRST_TICK reported
	// StopNoted: AT_STOP_WAITING reported (before entry).
	StopNoted bool
	// NeedActive: this call waits for the caller's Active even on a
	// buy-on-price strategy (the caller said "Wait for price", or the
	// trade bought on price stopped out before any Active).
	NeedActive bool `json:"need_active,omitempty"`
	// ReArmed: the call was armed again after its first trade (one
	// re-entry per call).
	ReArmed bool `json:"re_armed,omitempty"`
	// PriceBy: the caller said Active before the contract had a price. The
	// first price is checked against the call and buys; without one the
	// call is bought unchecked at PriceBy (BuyUnpriced). Zero = no wait.
	PriceBy time.Time `json:"price_by,omitzero"`
	// ConfirmedEarly: the caller said Active while the call still lacked a
	// level its channel needs; the last missing level buys.
	ConfirmedEarly bool `json:"confirmed_early,omitempty"`
}

func (a TGArm) key() string { return a.FNOExchange + ":" + a.FNOToken }

// TGPosition is the open trade. It is persisted by stratengine so a
// restart keeps the call's stop.
type TGPosition struct {
	Arm       TGArm     `json:"arm"`
	Entry     int64     `json:"entry"`             // option premium at entry (paise)
	SL        int64     `json:"sl"`                // stop (paise): the call's, raised by follow-ups
	Target    int64     `json:"target"`            // our target (paise), 0 = none
	Last      int64     `json:"last"`              // last premium seen (paise)
	Best      int64     `json:"best"`              // highest premium since entry (paise)
	Targets   []int64   `json:"targets,omitempty"` // the caller's targets (paise): the stop ladder
	EnteredTS time.Time `json:"entered_ts"`
	ManualSL  bool      `json:"manual_sl,omitempty"`  // SL was set by hand (dashboard)
	TrailRisk int64     `json:"trail_risk,omitempty"` // entry − stop when the trade started: the trail distance
	// Resting: bought with an exchange order (EntryCapPaise) that has not
	// filled yet; FillEntry clears it. False for older saved trades.
	Resting bool `json:"resting,omitempty"`
	// Lots bought and still held; T1Done once the partial exit at the
	// first target was sent. Lots 0 = an older saved trade (no partial).
	Lots     int64 `json:"lots,omitempty"`
	LotsLeft int64 `json:"lots_left,omitempty"`
	T1Done   bool  `json:"t1_done,omitempty"`
	// LateApplied: a fill away from the call's entry was handled (once).
	LateApplied bool `json:"late_applied,omitempty"`
	// StopLowered: the fill was below the call's entry and the stop moved
	// down to keep the call's risk (EARLY_FILL); the exchange stop follows
	// once (orderexec LowerStopAfterFill).
	StopLowered bool `json:"stop_lowered,omitempty"`
	// Rebased: bought below the call's stop on the caller's Active; the
	// levels were moved to keep the call's distances (FillEntry re-does
	// it from the fill).
	Rebased bool `json:"rebased,omitempty"`
	// DayHigh is the contract's last day high seen (Quote feed), to spot
	// a price touched between snapshots.
	DayHigh int64 `json:"day_high,omitempty"`
	// TargetHeld: the default targets wait for the LLM's (TargetHold);
	// the exchange order gets no target until then. HoldNoted: a target
	// touch during the hold was reported.
	TargetHeld bool `json:"target_held,omitempty"`
	HoldNoted  bool `json:"hold_noted,omitempty"`
}

// TGTargetHold is the event of a default target reached while the trade
// still waits for the LLM's targets; TGTargetHoldEnd ends that wait.
const (
	TGTargetHold    = "TARGET_HOLD"
	TGTargetHoldEnd = "TARGET_HOLD_END"
)

// TGPartialExit is the event of the lots sold at the first target.
const TGPartialExit = "PARTIAL_EXIT"

// Exit kinds of a level exit (Signal.ExitKind).
const (
	ExitAtStop   = "stop"
	ExitAtTarget = "target"
)

// TGTargetsSet: the call took the targets the LLM read from its message.
const TGTargetsSet = "TARGETS_SET"

// TGEntryModified: the caller moved a waiting call's entry ("Entry
// modify 215"); the stop and default targets moved by the same amount.
const TGEntryModified = "ENTRY_MODIFIED"

// TGRebased: the caller's Active came with our price at or below the
// call's stop; the stop (and default targets) moved down by that gap.
const TGRebased = "REBASED"

// TGLateFill is the event of a fill above the call's entry: the stop and
// the targets stay the call's.
const TGLateFill = "LATE_FILL"

// TGEarlyFill is the event of a fill below the call's entry: the stop (and
// default targets) moved down by the difference; the caller's targets stay.
const TGEarlyFill = "EARLY_FILL"

// Arm results.
const (
	TGArmed       = "ARMED"
	TGReplaced    = "REPLACED"     // same message was waiting
	TGSLRaised    = "SL_RAISED"    // edit of the held call raised its stop
	TGEditIgnored = "EDIT_IGNORED" // edit of the held call that would add risk
	TGLevelsSet   = "LEVELS_SET"   // stop/target set by hand (dashboard)
	TGParked      = "PARKED"       // BTST/next-day call held for the next session open
)

// TGWaitPriceEvent: the caller's "Wait for price" on a call not bought:
// it now waits for the caller's Active.
const TGWaitPriceEvent = "WAIT_PRICE"

// TGConfirmedHeld: the caller confirmed a trade already bought on price.
// Nothing is bought; a stop loss now ends the call (rearmForActive).
const TGConfirmedHeld = "CONFIRMED_IN_TRADE"

// TGActiveStale: the caller's confirmation price is far above our live
// premium, so the call was not bought.
const TGActiveStale = "ACTIVE_STALE"

// TGBookSkipped: the caller advised to take a small profit and there was
// none to take: nothing was sold, the call stays as it is.
const TGBookSkipped = "BOOK_SKIPPED"

// staleConfirm reports whether f, a confirmation that names the caller's
// price, is contradicted by our own premium of the waiting call a: the
// premium is more than the entry cap (2 % of the price without a cap)
// below it. The caller holds s.mu.
func (s *TelegramSignal) staleConfirm(a *TGArm, f model.TGFollowUp) (bool, string) {
	cp := f.ConfirmPricePaise
	if cp <= 0 || a.Last <= 0 {
		return false, ""
	}
	tol := s.capFor(a.Call)
	if tol <= 0 {
		tol = cp / 50
	}
	if a.Last >= cp-tol {
		return false, ""
	}
	return true, fmt.Sprintf("caller %s says %d but our premium is %d (more than %d below): not bought, call keeps waiting", f.Key(), cp, a.Last, tol)
}

// TGFirstTick is the first premium tick of an armed call's contract: the
// subscription works and the feed delivers.
const TGFirstTick = "FIRST_TICK"

// TGNoPriceCheck: bought on the caller's Active without a price of the
// contract, so the call was not checked against the market.
const TGNoPriceCheck = "NO_PRICE_CHECK"

// TGPriceWait is how long an Active waits for the contract's first price;
// tgPriceStale is when a wait a restart interrupted no longer buys.
const (
	TGPriceWait  = 2 * time.Second
	tgPriceStale = 2 * time.Minute
)

// TGAtStopWaiting: a call waiting for the caller's Active touched its
// stop; it keeps waiting (reported once per call).
const TGAtStopWaiting = "AT_STOP_WAITING"

// WaitsActive reports whether calls wait for the caller's "Active".
func (s *TelegramSignal) WaitsActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.WaitActive
}

// SetWaitActive switches between buying on the caller's "Active" and on
// price (dashboard channel settings). Waiting calls follow the new rule.
func (s *TelegramSignal) SetWaitActive(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.WaitActive = v
}

// SetEntryCap sets the channel's entry cap (premium paise above the
// call's entry) over the per-index caps; 0 = the per-index cap.
func (s *TelegramSignal) SetEntryCap(p int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.ChannelCapPaise = p
}

// SetLots sets the lots per new trade by underlying (dashboard setting). A
// held trade keeps its size.
func (s *TelegramSignal) SetLots(lots map[string]int64) {
	m := maps.Clone(lots)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.LotsByIndex = m
}

// SetTrail switches the trail stop on or off (dashboard channel
// settings). A stop the trail already raised stays.
func (s *TelegramSignal) SetTrail(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Trail = v
}

// Trails reports whether the trail stop is on (SetTrail).
func (s *TelegramSignal) Trails() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Trail
}

// EntryCap is the channel's own entry cap (SetEntryCap); 0 = not set.
func (s *TelegramSignal) EntryCap() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.ChannelCapPaise
}

// firstTickDetail names the premium and the feed's lag (exchange time to
// arrival) when both stamps are known.
func firstTickDetail(t model.Tick) string {
	d := fmt.Sprintf("premium=%d", t.Price)
	if !t.EventTS.IsZero() && !t.TickTS.IsZero() {
		d += fmt.Sprintf(" feed lag %dms", t.TickTS.Sub(t.EventTS).Milliseconds())
	}
	return d
}

// TelegramSignal trades option calls from a Telegram group: it buys the
// named contract when its premium reaches the call's trigger, exits at the
// call's stop, at its own target, or when the caller's reply says so. One
// trade at a time.
type TelegramSignal struct {
	mu    sync.Mutex
	name  string
	qty   int64
	cfg   TelegramSignalConfig
	arms  []TGArm
	aside []TGArm // replaced by a newer call on their contract (telegram_superseded.go)
	pos   *TGPosition

	// onEvent reports what happened to a call (callKey = TGSignal.Key).
	// Called with s.mu held: it must not block or call back.
	onEvent func(callKey, event, detail string)
	// onDrop reports a call dropped before entry (chart marker). Called
	// with s.mu held: it must not block or call back.
	onDrop func(a TGArm, reason string)
}

// NewTelegramSignal builds the strategy.
// name "" = TelegramSignalName.
func NewTelegramSignal(name string, qty int64, cfg TelegramSignalConfig) *TelegramSignal {
	if name == "" {
		name = TelegramSignalName
	}
	if cfg.ArmFor <= 0 {
		cfg.ArmFor = 30 * time.Minute
	}
	return &TelegramSignal{name: name, qty: qty, cfg: cfg}
}

// SetOnEvent sets the event callback (review log). It must not block.
func (s *TelegramSignal) SetOnEvent(f func(callKey, event, detail string)) {
	s.mu.Lock()
	s.onEvent = f
	s.mu.Unlock()
}

// SetOnDrop sets the callback for calls dropped before entry. It must not
// block.
func (s *TelegramSignal) SetOnDrop(f func(a TGArm, reason string)) {
	s.mu.Lock()
	s.onDrop = f
	s.mu.Unlock()
}

// drop reports a call that leaves the arms without an entry.
func (s *TelegramSignal) drop(a TGArm, reason string) {
	s.event(a.Call.Key(), "DROPPED", reason)
	if s.onDrop != nil {
		s.onDrop(a, reason)
	}
}

func (s *TelegramSignal) event(callKey, event, detail string) {
	log.Printf("[strategy] %s: call %s %s %s", s.Name(), callKey, event, detail)
	if s.onEvent != nil {
		s.onEvent(callKey, event, detail)
	}
}

func (s *TelegramSignal) Name() string { return s.name }

// qtyOf is a's signal quantity: its own, else the strategy's.
func (s *TelegramSignal) qtyOf(a TGArm) int64 {
	if a.Qty > 0 {
		return a.Qty
	}
	return s.qty
}

func (s *TelegramSignal) OnTFCandle(model.TFCandle) *Signal { return nil }

// Arm queues a call. A call from the same message (an edit or repeat) or
// for the same contract replaces the waiting one. An edit of the call we
// hold only raises its stop.
func (s *TelegramSignal) Arm(a TGArm) (string, error) {
	if err := a.Call.Validate(); err != nil {
		return "", err
	}
	if a.FNOToken == "" || a.FNOExchange == "" {
		return "", fmt.Errorf("no contract")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.pos; p != nil {
		if a.Call.Edited && p.Arm.Call.Key() == a.Call.Key() {
			if d := callChange(p.Arm, a); d != "" {
				// Contract or entry changed on a bought call: keep the
				// position, tell the operator (an unfilled one is
				// replaced earlier, by ReplaceResting).
				return TGEditIgnored, fmt.Errorf("caller edited the held call (%s); position kept", d)
			}
			return s.raiseSL(p, a.Call.SLPaise, "edited call")
		}
		return "", fmt.Errorf("position open in %s", p.Arm.FNOSymbol)
	}
	if i := s.asideIdx(a.Call.Key()); i >= 0 {
		// An edit of a replaced call: new levels, and it still waits for
		// the caller's reply.
		a.ArmedAt = s.aside[i].ArmedAt
		s.aside[i] = a
		return TGSuperseded, nil
	}
	s.supersede(a)
	if i := s.waitingIdx(a.Call.Key()); i >= 0 {
		// An edit changes the levels, not what the call waits for.
		before := s.missingLevels(s.arms[i].Call)
		a.NeedActive, a.ReArmed, a.ConfirmedEarly = s.arms[i].NeedActive, s.arms[i].ReArmed, s.arms[i].ConfirmedEarly
		s.arms[i] = a
		// No price is known for the edited call yet, so this buys nothing
		// here: the next tick does, or BuyUnpriced.
		s.levelsChanged(i, before, a.Call.ReceivedAt, a.Call.RecvLagMS)
		return TGReplaced, nil
	}
	s.arms = append(s.arms, a)
	return TGArmed, nil
}

// waitingIdx is the index of the waiting call key, -1 without one. The
// caller holds s.mu.
func (s *TelegramSignal) waitingIdx(key string) int {
	return slices.IndexFunc(s.arms, func(a TGArm) bool { return a.Call.Key() == key })
}

// Waits reports whether call key waits for its entry, or was replaced and
// waits for the caller's reply.
func (s *TelegramSignal) Waits(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waitingIdx(key) >= 0 || s.asideIdx(key) >= 0
}

// Holds reports whether call key is bought, or its entry order is out.
func (s *TelegramSignal) Holds(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pos != nil && s.pos.Arm.Call.Key() == key
}

// RemoveWaiting takes the waiting call key out; false without one. With a
// reason it is reported as dropped, without one (parked) it is not.
func (s *TelegramSignal) RemoveWaiting(key, reason string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	from := &s.arms
	i := s.waitingIdx(key)
	if i < 0 {
		from, i = &s.aside, s.asideIdx(key)
	}
	if i < 0 {
		return false
	}
	a := (*from)[i]
	*from = slices.Delete(*from, i, i+1)
	if reason != "" {
		s.drop(a, reason)
	}
	return true
}

// callChange names what an edit changed in the call's contract or entry,
// "" when only the stop or targets changed.
func callChange(old, edited TGArm) string {
	switch {
	case old.key() != edited.key():
		return fmt.Sprintf("contract %s → %s", old.FNOSymbol, edited.FNOSymbol)
	case old.Call.TriggerPaise != edited.Call.TriggerPaise:
		return fmt.Sprintf("entry %d → %d", old.Call.TriggerPaise, edited.Call.TriggerPaise)
	}
	return ""
}

// ReplaceResting handles an edit of the call whose entry order is still
// resting unfilled, when the edit changes its contract or entry: the
// entry is exited (the executor cancels the resting order; anything that
// filled first is sold) and the edited call waits for a new "Active". It
// returns that exit signal, or nil when the edit is not such a change.
func (s *TelegramSignal) ReplaceResting(a TGArm) *Signal {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pos
	if p == nil || !p.Resting || !a.Call.Edited || p.Arm.Call.Key() != a.Call.Key() {
		return nil
	}
	d := callChange(p.Arm, a)
	if d == "" {
		return nil
	}
	reason := "TG CALL EDITED before fill: " + d
	s.event(p.Arm.Call.Key(), TGReplaced, reason+"; entry order cancelled, waiting for a new Active")
	sig := s.exit(reason)
	s.arms = append(s.arms, a)
	return sig
}

// raiseSL moves the held stop up to sl when that lowers risk: above the
// current stop and below the last premium. The caller holds s.mu.
func (s *TelegramSignal) raiseSL(p *TGPosition, sl int64, why string) (string, error) {
	switch {
	case sl <= p.SL:
		return TGEditIgnored, fmt.Errorf("%s: stop %d not above current %d", why, sl, p.SL)
	case p.Last > 0 && sl >= p.Last:
		return TGEditIgnored, fmt.Errorf("%s: stop %d not below premium %d", why, sl, p.Last)
	}
	old := p.SL
	p.SL, p.ManualSL = sl, false
	s.event(p.Arm.Call.Key(), TGSLRaised, fmt.Sprintf("%s: stop %d → %d", why, old, sl))
	return TGSLRaised, nil
}

// SetLevels applies a dashboard edit to the open trade's premium stop and
// target. Index levels are refused: a call's levels are premiums. A stop
// must sit below the last premium and a target above it, or the edit is
// refused whole. A hand stop may be lower than the call's: the user
// decides. The ladder still raises it from there.
func (s *TelegramSignal) SetLevels(side PositionSide, fnoToken string, e LevelEdit) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pos
	switch {
	case e.IndexStop != 0 || e.IndexTarget != 0 || e.IndexTrail != 0:
		return fmt.Errorf("%s levels are option premiums, not index", s.Name())
	case p == nil || p.Arm.Call.Side() != side:
		return fmt.Errorf("no open %s %s position", s.Name(), side)
	case fnoToken != "" && p.Arm.FNOToken != fnoToken && !strings.HasSuffix(fnoToken, ":"+p.Arm.FNOToken):
		return fmt.Errorf("position holds %s, not %s", p.Arm.FNOToken, fnoToken)
	}
	if e.FNOSL > 0 || e.FNOTarget > 0 {
		if p.Last <= 0 {
			return fmt.Errorf("no option price yet")
		}
		if e.FNOSL > 0 && e.FNOSL >= p.Last {
			return fmt.Errorf("premium stop %d is not below LTP %d", e.FNOSL, p.Last)
		}
		if e.FNOTarget > 0 && e.FNOTarget <= p.Last {
			return fmt.Errorf("premium target %d is not above LTP %d", e.FNOTarget, p.Last)
		}
	}
	if e.FNOSL > 0 {
		p.SL, p.ManualSL = e.FNOSL, true
	}
	switch {
	case e.FNOTarget > 0:
		p.Target = e.FNOTarget
	case e.FNOTarget < 0:
		p.Target = 0
	}
	s.event(p.Arm.Call.Key(), TGLevelsSet, fmt.Sprintf("by hand: stop %d target %d", p.SL, p.Target))
	return nil
}

// FollowUp applies the caller's message about an earlier call. It acts
// only on the call it is linked to: by reply, or, without a reply, when
// exactly one call is open and the message names its strike. It returns
// the exit to send, if any, and what was done.
func (s *TelegramSignal) FollowUp(f model.TGFollowUp) (*Signal, string, error) {
	if err := f.Validate(); err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if i := s.asideIdx(f.CallKey()); i >= 0 {
		return s.followAside(i, f)
	}
	held, armIdx, err := s.linkFollowUp(f)
	if err != nil {
		return nil, "", err
	}
	if f.Late() {
		// Sent before this trade began (the call was sold and bought again
		// since), it is about the earlier one. SentAt is in whole seconds.
		if !held {
			return nil, "", fmt.Errorf("late exit: the call is not held")
		}
		if !f.SentAt.After(s.pos.EnteredTS) {
			return nil, "", fmt.Errorf("late exit posted before this trade began")
		}
	}
	reason := fmt.Sprintf("TG CALLER %s msg=%s", strings.ToUpper(string(f.Action)), f.Key())
	if f.Action == model.TGActivate {
		return s.activate(held, armIdx, f)
	}
	if !held && (f.Action == model.TGSetTargets || f.Action == model.TGModifyEntry || f.Action == model.TGMoveSL) {
		before := s.missingLevels(s.arms[armIdx].Call)
		sig, res, err := s.changeWaiting(armIdx, f)
		if err != nil {
			return nil, res, err
		}
		if bought, r, ok := s.levelsChanged(armIdx, before, f.ReceivedAt, f.RecvLagMS); ok {
			return bought, r, nil
		}
		return sig, res, nil
	}
	if f.Action == model.TGSetTargets {
		return s.setTargets(held, armIdx, f.Targets)
	}
	if f.Action == model.TGModifyEntry {
		return s.modifyEntry(held, armIdx, f)
	}
	if f.Action == model.TGWaitPrice {
		return s.waitPrice(held, armIdx, f, reason)
	}
	if f.Action == model.TGSafeBook {
		return s.safeBook(held, armIdx, f)
	}
	switch {
	case held && f.Action == model.TGMoveSL:
		res, err := s.raiseSL(s.pos, f.NewSLPaise, "caller "+f.Key())
		return nil, res, err
	case held:
		s.exitEvent(s.pos, reason)
		return s.exit(reason), "EXIT", nil
	default: // exit / sl_hit / target_hit / cancel before entry
		a := s.arms[armIdx]
		s.arms = append(s.arms[:armIdx], s.arms[armIdx+1:]...)
		s.drop(a, reason)
		return nil, "DROPPED", nil
	}
}

// changeWaiting applies new levels to the waiting call at armIdx. The caller
// holds s.mu.
func (s *TelegramSignal) changeWaiting(armIdx int, f model.TGFollowUp) (*Signal, string, error) {
	switch f.Action {
	case model.TGSetTargets:
		return s.setTargets(false, armIdx, f.Targets)
	case model.TGModifyEntry:
		return s.modifyEntry(false, armIdx, f)
	}
	a := &s.arms[armIdx]
	low := a.Call.SLPaise
	if s.cfg.NeedSL && a.Call.SLDefault {
		low = 0 // our default was only a placeholder: any stop of the caller's
	}
	if f.NewSLPaise <= low || f.NewSLPaise >= a.Call.TriggerPaise {
		return nil, "", fmt.Errorf("stop %d not between current %d and entry %d", f.NewSLPaise, low, a.Call.TriggerPaise)
	}
	if f.NewSLPaise < a.Call.SLPaise {
		a.AboveSL, a.StopNoted = a.Last > f.NewSLPaise, false
	}
	a.Call.SLPaise, a.Call.SLDefault = f.NewSLPaise, false
	s.event(a.Call.Key(), TGSLRaised, "waiting call, caller "+f.Key())
	return nil, TGSLRaised, nil
}

// activate applies the caller's confirmation ("Active" or a price post). A
// waiting call buys on it, on a buy-on-price strategy too: the price or the
// caller, whichever comes first. A trade already bought on price only
// remembers it, so its stop loss ends the call. With an entry cap
// it buys at once, in this same step, whatever premium our feed shows: the
// caller's message is the signal. Only a contract with no price yet waits,
// at most TGPriceWait, for its first one, which shows a misread contract.
// Without a cap it buys now with a premium already seen, else on the next
// tick. The caller holds s.mu.
func (s *TelegramSignal) activate(held bool, armIdx int, f model.TGFollowUp) (*Signal, string, error) {
	if held {
		if s.pos.Arm.Active {
			return nil, "", fmt.Errorf("call already held")
		}
		s.pos.Arm.Active = true
		s.event(s.pos.Arm.Call.Key(), TGConfirmedHeld, "caller "+f.Key())
		return nil, TGConfirmedHeld, nil
	}
	a := &s.arms[armIdx]
	if stale, why := s.staleConfirm(a, f); stale {
		// The caller's price is not ours: it never reached the call's
		// entry on our feed (Dec 23 #5938: "Buy at 121" while our premium
		// was 99.75). Nothing is bought; the call keeps waiting.
		s.event(a.Call.Key(), TGActiveStale, why)
		return nil, TGActiveStale, nil
	}
	if m := s.missingLevels(a.Call); m != "" {
		a.ConfirmedEarly = true
		s.event(a.Call.Key(), TGLevelsMissing, "caller "+f.Key()+" says Active: "+WaitingForLevels(m))
		return nil, TGLevelsMissing, nil
	}
	sig, res := s.confirm(armIdx, "caller "+f.Key(), f.ReceivedAt, f.RecvLagMS)
	return sig, res, nil
}

// confirm marks the waiting call at armIdx confirmed by the caller's post
// received at at, and buys it when it can. The caller holds s.mu.
func (s *TelegramSignal) confirm(armIdx int, detail string, at time.Time, lagMS int64) (*Signal, string) {
	a := &s.arms[armIdx]
	a.Active, a.ConfirmedEarly = true, false
	a.TriggerAt, a.TriggerLagMS = at, lagMS
	if a.Last > 0 {
		detail += fmt.Sprintf(" premium=%d", a.Last)
	}
	capP := s.capFor(a.Call)
	if capP > 0 {
		detail += fmt.Sprintf(" limit=%d", a.Call.TriggerPaise+capP)
	}
	s.event(a.Call.Key(), "ACTIVE", detail)
	if capP > 0 {
		if a.Last <= 0 {
			a.PriceBy = time.Now().Add(TGPriceWait)
			return nil, "ACTIVE"
		}
		return s.buyActive(armIdx, time.Now())
	}
	if a.Last <= 0 {
		return nil, "ACTIVE"
	}
	n := len(s.arms)
	sig := s.tryActiveEntry(armIdx, a.Last, time.Now())
	switch {
	case sig != nil:
		return sig, "ENTERED"
	case len(s.arms) < n:
		return nil, "DROPPED"
	}
	return nil, "ACTIVE"
}

// buyActive buys the confirmed call at i with its entry cap: at the last
// premium, or at the call's entry when none was seen. The caller holds s.mu.
func (s *TelegramSignal) buyActive(i int, now time.Time) (*Signal, string) {
	a := &s.arms[i]
	a.PriceBy = time.Time{}
	capP := s.capFor(a.Call)
	// Our premium already above the cap: no trade.
	if limit := a.Call.TriggerPaise + capP; a.Last > limit {
		if !s.waitsActive(a) {
			return nil, "ACTIVE" // buy on price: the next tick rests an order at the limit
		}
		s.drop(*a, fmt.Sprintf("premium %d above cap %d (entry %d + %d) when Active", a.Last, limit, a.Call.TriggerPaise, capP))
		s.arms = append(s.arms[:i], s.arms[i+1:]...)
		return nil, "DROPPED"
	}
	price := a.Last
	if price <= 0 {
		price = a.Call.TriggerPaise
	}
	// The caller's Active is the signal: buy even when our price is at or
	// below the call's stop, with the stop (and default targets) moved to
	// the same distance from where we buy.
	rebase := a.Last > 0 && a.Last <= a.Call.SLPaise
	if rebase {
		s.rebaseLevels(a, a.Last)
	}
	sig := s.enter(*a, price, now)
	if rebase && s.pos != nil {
		s.pos.Rebased = true
	}
	return sig, "ENTERED"
}

// AwaitsPrice reports whether call key was confirmed and waits for its
// contract's first price.
func (s *TelegramSignal) AwaitsPrice(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.waitingIdx(key)
	return i >= 0 && !s.arms[i].PriceBy.IsZero()
}

// BuyUnpriced buys the confirmed call key whose contract still has no price
// (AwaitsPrice): a dead feed must not block the caller's signal. nil when
// it no longer waits.
func (s *TelegramSignal) BuyUnpriced(key string, now time.Time) *Signal {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.waitingIdx(key)
	if s.pos != nil || i < 0 || s.arms[i].PriceBy.IsZero() {
		return nil
	}
	if s.missingLevels(s.arms[i].Call) != "" { // switched on since the Active
		s.arms[i].holdForLevels()
		return nil
	}
	s.event(key, TGNoPriceCheck, fmt.Sprintf("no price of %s within %s of Active", s.arms[i].FNOSymbol, TGPriceWait))
	sig, _ := s.buyActive(i, now)
	return sig
}

// tryActiveEntry buys an activated call at price, or drops it when the
// premium is at its stop or ran past the chase limit. The caller holds s.mu.
func (s *TelegramSignal) tryActiveEntry(i int, price int64, now time.Time) *Signal {
	a := s.arms[i]
	c := a.Call
	drop := ""
	switch {
	case price <= c.SLPaise && a.AboveSL:
		drop = fmt.Sprintf("premium %d at stop %d when Active", price, c.SLPaise)
	case price <= c.SLPaise:
		// Never above the stop yet: buy once it is, never below it.
		s.arms[i].Seen, s.arms[i].Last = true, price
		return nil
	case s.capFor(c) == 0 && price*100 > c.TriggerPaise*(100+s.cfg.MaxChasePct):
		drop = fmt.Sprintf("missed: premium %d more than %d%% above entry %d when Active", price, s.cfg.MaxChasePct, c.TriggerPaise)
	}
	if drop != "" {
		s.drop(a, drop)
		s.arms = append(s.arms[:i], s.arms[i+1:]...)
		return nil
	}
	return s.enter(a, price, now)
}

// linkFollowUp finds the call f is about: held is true for the open
// position, else armIdx is the waiting call. The caller holds s.mu.
func (s *TelegramSignal) linkFollowUp(f model.TGFollowUp) (held bool, armIdx int, err error) {
	if key := f.CallKey(); key != "" {
		if s.pos != nil && s.pos.Arm.Call.Key() == key {
			return true, -1, nil
		}
		for i, a := range s.arms {
			if a.Call.Key() == key {
				return false, i, nil
			}
		}
		return false, -1, fmt.Errorf("UNLINKED: reply to %s, which is neither held nor waiting", key)
	}
	open := len(s.arms)
	if s.pos != nil {
		open++
	}
	if open != 1 {
		return false, -1, fmt.Errorf("UNLINKED: not a reply and %d calls open", open)
	}
	call := func(c model.TGSignal) error {
		if f.Strike == 0 || f.Strike != c.Strike || (f.OptionType != "" && f.OptionType != c.OptionType) {
			return fmt.Errorf("UNLINKED: not a reply and names %d%s, open call is %d%s", f.Strike, f.OptionType, c.Strike, c.OptionType)
		}
		return nil
	}
	if s.pos != nil {
		return true, -1, call(s.pos.Arm.Call)
	}
	return false, 0, call(s.arms[0].Call)
}

// Arms returns the calls waiting for their trigger.
func (s *TelegramSignal) Arms() []TGArm {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]TGArm(nil), s.arms...)
}

// Position returns a copy of the open trade, or nil.
func (s *TelegramSignal) Position() *TGPosition {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pos == nil {
		return nil
	}
	p := *s.pos
	return &p
}

// Restore reinstates a trade after a restart.
func (s *TelegramSignal) Restore(p TGPosition) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pos = &p
	s.arms = nil
}

// RestoreArms reinstates calls saved while they waited to enter, after a
// restart. Calls past the arm window are skipped, and nothing is restored
// while a trade is open (entering drops every waiting call). It returns
// the calls kept.
func (s *TelegramSignal) RestoreArms(arms []TGArm, now time.Time) []TGArm {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pos != nil {
		return nil
	}
	var kept []TGArm
	for _, a := range arms {
		if s.cfg.ArmFor > 0 && now.Sub(a.ArmedAt) > s.cfg.ArmFor {
			continue
		}
		dup := false
		for _, b := range s.arms {
			if b.Call.Key() == a.Call.Key() {
				dup = true
			}
		}
		if !dup {
			s.arms = append(s.arms, a)
			kept = append(kept, a)
		}
	}
	return kept
}

// FillEntry sets the open trade's entry to its fill price (an exchange
// order can fill below the cap), and the own target with it.
func (s *TelegramSignal) FillEntry(side PositionSide, price int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pos == nil || s.pos.Arm.Call.Side() != side || price <= 0 {
		return
	}
	if s.pos.Resting {
		s.pos.Best = price // prices before the fill are not ours
	}
	s.pos.Resting = false
	s.pos.Entry = price
	if s.cfg.TargetPct > 0 && !(s.cfg.CallTargets && len(s.pos.Targets) > 0) {
		s.pos.Target = price * (100 + s.cfg.TargetPct) / 100
	}
	if s.pos.Rebased {
		s.refitRebased(s.pos, price)
	} else {
		s.applyFillGap(s.pos, price)
	}
	if !s.pos.ManualSL {
		s.pos.setTrailRisk()
	}
	s.dropTargetsAtOrBelowEntry(s.pos)
}

// refitRebased moves a rebased trade's levels from the price it was
// rebased at to its fill. The caller holds s.mu.
func (s *TelegramSignal) refitRebased(p *TGPosition, fill int64) {
	d := fill - p.Last
	if p.Last <= 0 || d == 0 {
		return
	}
	if !p.ManualSL {
		p.SL += d
		if d < 0 {
			p.StopLowered = true
		}
	}
	if p.Arm.Call.TargetsDefault {
		for i := range p.Targets {
			p.Targets[i] += d
		}
		if p.Target > 0 {
			p.Target += d
		}
	}
	s.event(p.Arm.Call.Key(), TGRebased, fmt.Sprintf("filled at %d: stop %d, targets %v", fill, p.SL, p.Targets))
}

// applyFillGap handles a fill away from the call's entry, once per trade.
// Above it (late) the stop and the targets stay where they are: the
// caller's levels hold whatever we paid. Below it the stop moves down by
// the difference, default targets too; the caller's own targets stay. A
// stop set by hand is kept. The caller holds s.mu.
func (s *TelegramSignal) applyFillGap(p *TGPosition, fill int64) {
	late := fill - p.Arm.Call.TriggerPaise
	if late == 0 || p.LateApplied {
		return
	}
	p.LateApplied = true
	if late < 0 {
		s.shiftForEarlyFill(p, fill, -late)
		return
	}
	s.event(p.Arm.Call.Key(), TGLateFill, fmt.Sprintf("fill %d is %d above entry %d: stop %d unchanged, targets unchanged %v",
		fill, late, p.Arm.Call.TriggerPaise, p.SL, p.Targets))
}

// shiftForEarlyFill moves the stop down by gap (we bought gap below the
// call's entry), and default targets with it. The caller holds s.mu.
func (s *TelegramSignal) shiftForEarlyFill(p *TGPosition, fill, gap int64) {
	oldSL := p.SL
	if !p.ManualSL && p.SL > 0 {
		p.SL = max(p.SL-gap, 5)
		p.StopLowered = p.SL < oldSL
	}
	oldT := append([]int64(nil), p.Targets...)
	if p.Arm.Call.TargetsDefault {
		if slices.Contains(p.Targets, p.Target) {
			p.Target -= gap
		}
		for i := range p.Targets {
			p.Targets[i] -= gap
		}
	}
	s.event(p.Arm.Call.Key(), TGEarlyFill, fmt.Sprintf("fill %d is %d below entry %d: stop %d→%d, targets %v→%v",
		fill, gap, p.Arm.Call.TriggerPaise, oldSL, p.SL, oldT, p.Targets))
}

// CancelEntry forgets an entry stratengine refused, so the strategy does
// not think it holds a position.
func (s *TelegramSignal) CancelEntry(side PositionSide, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pos != nil && s.pos.Arm.Call.Side() == side {
		s.event(s.pos.Arm.Call.Key(), "ENTRY_REFUSED", reason)
		s.pos = nil
	}
}

// ForceExitAll exits the open trade (EOD) and drops waiting calls.
func (s *TelegramSignal) ForceExitAll(reason string) []Signal {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.arms {
		s.drop(a, reason)
	}
	s.arms, s.aside = nil, nil
	if s.pos == nil {
		return nil
	}
	s.exitEvent(s.pos, reason)
	sig := s.exit(reason)
	return []Signal{*sig}
}

// ExitRequested closes the trade on side for an outside reason (dashboard).
func (s *TelegramSignal) ExitRequested(side PositionSide, fnoToken, reason string) *Signal {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pos == nil || s.pos.Arm.Call.Side() != side {
		return nil
	}
	if fnoToken != "" && s.pos.Arm.FNOToken != fnoToken && !strings.HasSuffix(fnoToken, ":"+s.pos.Arm.FNOToken) {
		return nil
	}
	s.exitEvent(s.pos, reason)
	return s.exit(reason)
}

// OnTick watches the waiting and held contracts' premiums.
func (s *TelegramSignal) OnTick(tick model.Tick) *Signal {
	price := tick.Price
	if price <= 0 {
		return nil
	}
	key := tick.Exchange + ":" + tick.Token
	now := tick.CanonicalTS()

	s.mu.Lock()
	defer s.mu.Unlock()

	if p := s.pos; p != nil {
		if key != p.Arm.key() {
			return nil
		}
		p.Last = price
		// high: the highest price traded since the last tick. Angel sends
		// snapshots; a rise of the day high shows a price touched in
		// between that neither snapshot's LTP shows. The first day high
		// seen is only remembered (it may be from before our entry).
		high := price
		if tick.DayHigh > 0 {
			if p.DayHigh > 0 && tick.DayHigh > p.DayHigh && tick.DayHigh > high {
				high = tick.DayHigh
			}
			if tick.DayHigh > p.DayHigh {
				p.DayHigh = tick.DayHigh
			}
		}
		// An order that has not filled holds nothing: no best price and no
		// raised stop until FillEntry.
		if high > p.Best && !p.Resting {
			p.Best = high
			stop, rung := s.ladderStop(p)
			if t, why := s.trailStop(p); t > stop && t >= p.SL+s.cfg.TrailStepPaise {
				stop, rung = t, why
			}
			if stop > p.SL && stop < price {
				old := p.SL
				p.SL, p.ManualSL = stop, false
				s.event(p.Arm.Call.Key(), TGSLRaised, fmt.Sprintf("%s → stop %d (was %d)", rung, stop, old))
			}
		}
		if p.TargetHeld && !s.targetsPending(p.Arm.Call, now) {
			p.TargetHeld = false
			s.event(p.Arm.Call.Key(), TGTargetHoldEnd, fmt.Sprintf("no targets from the LLM: default targets %v apply", p.Targets))
		}
		var reason string
		at, kind := p.SL, ExitAtStop
		switch {
		case price <= p.SL && p.ManualSL:
			reason = fmt.Sprintf("TG MANUAL STOP premium=%d stop=%d entry=%d best=%d", price, p.SL, p.Entry, p.Best)
		case price <= p.SL && p.SL > p.Arm.Call.SLPaise:
			reason = fmt.Sprintf("TG RAISED STOP premium=%d stop=%d entry=%d best=%d", price, p.SL, p.Entry, p.Best)
		case price <= p.SL:
			reason = fmt.Sprintf("TG SL premium=%d sl=%d entry=%d", price, p.SL, p.Entry)
		case p.TargetHeld:
			// Stops above still exit; a default target waits for the
			// LLM's targets.
			if p.Target > 0 && high >= p.Target && !p.HoldNoted {
				p.HoldNoted = true
				s.event(p.Arm.Call.Key(), TGTargetHold, fmt.Sprintf("premium %d at default target %d, waiting for the caller's targets", high, p.Target))
			}
			return nil
		case s.partialDue(p, high):
			return s.partialExit(p, high)
		case p.Target > 0 && high >= p.Target:
			at, kind = p.Target, ExitAtTarget
			reason = fmt.Sprintf("TG TARGET premium=%d target=%d sell=%d entry=%d", high, p.Target, at, p.Entry)
		default:
			return nil
		}
		s.exitEvent(p, reason)
		sig := s.exit(reason)
		sig.ExitAtPaise, sig.ExitKind = at, kind
		if kind == ExitAtStop {
			// Bought on price and stopped before the caller confirmed:
			// the caller's own entry may still come.
			s.rearmForActive(p.Arm, now, "stopped out before the caller's Active")
		}
		return sig
	}

	s.expire(now)
	for i := range s.arms {
		a := &s.arms[i]
		if a.key() != key {
			continue
		}
		c := a.Call
		if !a.Ticked {
			a.Ticked = true
			s.event(c.Key(), TGFirstTick, firstTickDetail(tick))
		}
		drop := ""
		switch {
		case !a.Seen && s.cfg.MaxPriceGapPct > 0 && gapPct(price, c.TriggerPaise) > s.cfg.MaxPriceGapPct:
			drop = fmt.Sprintf("premium %d is more than %d%% from entry %d — call misread or wrong contract", price, s.cfg.MaxPriceGapPct, c.TriggerPaise)
		case !a.PriceBy.IsZero() && time.Since(a.PriceBy) > tgPriceStale:
			drop = fmt.Sprintf("Active at %s not bought before a restart: too old", a.PriceBy.Add(-TGPriceWait).Format("15:04:05"))
		case s.missingLevels(c) != "":
			// The channel needs a level the caller has not given: no buy.
			a.holdForLevels()
			a.Seen, a.Last = true, price
			if price > c.SLPaise {
				a.AboveSL = true
			}
			return nil
		case a.ConfirmedEarly:
			// Its levels are no longer needed (switched off on the dashboard).
			a.Seen, a.Last = true, price
			sig, _ := s.confirm(i, "confirmed earlier, levels no longer needed", now, 0)
			return sig
		case !a.PriceBy.IsZero() && s.capFor(c) > 0:
			a.Seen, a.Last = true, price
			sig, _ := s.buyActive(i, now)
			return sig
		case a.Active:
			return s.tryActiveEntry(i, price, now)
		case s.waitsActive(a):
			// Waiting for the caller's "Active": the price only waits, the
			// stop does not drop the call. Active at the stop refuses it
			// (tryActiveEntry); no Active within ArmFor expires it.
			if price <= c.SLPaise && a.AboveSL && !a.StopNoted {
				a.StopNoted = true
				s.event(c.Key(), TGAtStopWaiting, fmt.Sprintf("premium %d at stop %d, still waiting for Active", price, c.SLPaise))
			}
			a.Seen, a.Last = true, price
			if price > c.SLPaise {
				a.AboveSL = true
			}
			return nil
		case price <= c.SLPaise && a.AboveSL:
			// Buy on price: a touch of the stop before entry is only
			// reported; the call waits for its entry (Dec 9 #5925 was
			// dropped at the stop, then ran from 310 to 342).
			if !a.StopNoted {
				a.StopNoted = true
				s.event(c.Key(), TGAtStopWaiting, fmt.Sprintf("premium %d at stop %d, still waiting for entry %d", price, c.SLPaise, c.TriggerPaise))
			}
			a.Seen, a.Last = true, price
			return nil
		case price <= c.SLPaise || price < c.TriggerPaise:
			// Below the entry (a premium still under the stop is a breakout
			// call).
			a.Seen, a.Last = true, price
			if price > c.SLPaise {
				a.AboveSL = true
			}
			return nil
		case s.capFor(c) == 0 && price*100 > c.TriggerPaise*(100+s.cfg.MaxChasePct):
			drop = fmt.Sprintf("missed: premium %d more than %d%% above entry %d", price, s.cfg.MaxChasePct, c.TriggerPaise)
		}
		if drop != "" {
			s.drop(*a, drop)
			s.arms = append(s.arms[:i], s.arms[i+1:]...)
			return nil
		}
		return s.enter(*a, price, now)
	}
	return nil
}

// waitsActive reports whether call a buys only on the caller's Active.
func (s *TelegramSignal) waitsActive(a *TGArm) bool {
	return s.cfg.WaitActive || a.NeedActive
}

// rearmForActive arms the call of a trade bought on price again, to wait
// for the caller's Active for the rest of its arm window. Only on a
// buy-on-price strategy, only when the trade was not confirmed, and once
// per call. The caller holds s.mu and has cleared s.pos.
func (s *TelegramSignal) rearmForActive(a TGArm, now time.Time, why string) {
	if s.cfg.WaitActive || a.Active || a.NeedActive || a.ReArmed || now.Sub(a.ArmedAt) > s.cfg.ArmFor {
		return
	}
	a.NeedActive, a.ReArmed = true, true
	a.Active, a.Seen, a.Last, a.AboveSL, a.StopNoted = false, false, 0, false, false
	s.arms = append(s.arms, a)
	s.event(a.Call.Key(), TGArmed, fmt.Sprintf("%s: waits for the caller's Active until %s", why, a.ArmedAt.Add(s.cfg.ArmFor).Format("15:04")))
}

// waitPrice applies the caller's "Wait for price". A waiting call waits
// for the caller's Active; a trade bought on price and not confirmed is
// sold and the call waits for the Active; a confirmed trade stays.
func (s *TelegramSignal) waitPrice(held bool, armIdx int, f model.TGFollowUp, reason string) (*Signal, string, error) {
	if !held {
		a := &s.arms[armIdx]
		if s.waitsActive(a) && !a.ConfirmedEarly {
			return nil, "", fmt.Errorf("call already waits for Active")
		}
		a.NeedActive, a.ConfirmedEarly = true, false
		s.event(a.Call.Key(), TGWaitPriceEvent, "caller "+f.Key()+": waits for the caller's Active")
		return nil, TGWaitPriceEvent, nil
	}
	p := s.pos
	if s.cfg.WaitActive || p.Arm.Active || p.Arm.NeedActive {
		return nil, "", fmt.Errorf("trade confirmed by the caller, kept")
	}
	s.exitEvent(p, reason)
	sig := s.exit(reason)
	at := f.ReceivedAt
	if at.IsZero() {
		at = time.Now()
	}
	s.rearmForActive(p.Arm, at, "caller says wait for price")
	return sig, "EXIT", nil
}

// safeBook applies the caller's advice to take a small profit: a filled
// trade whose premium is above our buy price is sold whole; any other trade
// keeps its stop and targets, and a waiting call keeps waiting. The caller
// holds s.mu.
func (s *TelegramSignal) safeBook(held bool, armIdx int, f model.TGFollowUp) (*Signal, string, error) {
	if !held {
		s.event(s.arms[armIdx].Call.Key(), TGBookSkipped, "not bought yet, caller "+f.Key())
		return nil, TGBookSkipped, nil
	}
	p := s.pos
	switch {
	case p.Resting:
		s.event(p.Arm.Call.Key(), TGBookSkipped, "entry order not filled yet, caller "+f.Key())
		return nil, TGBookSkipped, nil
	case p.Last <= p.Entry:
		s.event(p.Arm.Call.Key(), TGBookSkipped, fmt.Sprintf("premium %d not above entry %d, stop %d kept, caller %s", p.Last, p.Entry, p.SL, f.Key()))
		return nil, TGBookSkipped, nil
	}
	reason := fmt.Sprintf("TG CALLER book small profit premium=%d entry=%d msg=%s", p.Last, p.Entry, f.Key())
	s.exitEvent(p, reason)
	return s.exit(reason), "EXIT", nil
}

// ladderStop is the stop the caller's targets allow for p.Best: T1 → our
// entry, T[i] → T[i-1], past the last target → also LadderTrailPct below
// the best. A call without targets steps to entry at +LadderTrailPct and
// trails from there. 0 when no rung is reached.
func (s *TelegramSignal) ladderStop(p *TGPosition) (int64, string) {
	trail := s.cfg.LadderTrailPct
	if trail <= 0 {
		return 0, ""
	}
	best := p.Best
	targets := p.Targets
	if len(targets) == 0 {
		targets = []int64{p.Entry * (100 + trail) / 100}
	}
	var stop int64
	rung := ""
	for i, t := range targets {
		if best < t {
			break
		}
		if i == 0 {
			stop, rung = p.Entry, fmt.Sprintf("T1 %d reached: cost", t)
		} else {
			stop, rung = targets[i-1], fmt.Sprintf("T%d %d reached: stop to T%d", i+1, t, i)
		}
	}
	if best >= targets[len(targets)-1] {
		if t := best * (100 - trail) / 100; t > stop {
			stop, rung = t, fmt.Sprintf("past last target, trail %d%% below best %d", trail, best)
		}
	}
	return stop, rung
}

// setTrailRisk records the trade's distance from entry to stop, which the
// trail keeps below the best premium.
func (p *TGPosition) setTrailRisk() {
	if p.SL > 0 && p.Entry > p.SL {
		p.TrailRisk = p.Entry - p.SL
	}
}

// trailStop is the stop the trail allows for p.Best: the trade's own
// distance (TrailRisk) below the best premium, from entry. 0 when the
// trail is off or the trade has no distance.
func (s *TelegramSignal) trailStop(p *TGPosition) (int64, string) {
	if !s.cfg.Trail {
		return 0, ""
	}
	risk := p.TrailRisk
	if risk <= 0 { // restored from a snapshot before the trail
		risk = p.Entry - p.Arm.Call.SLPaise
	}
	if risk <= 0 {
		return 0, ""
	}
	be := s.cfg.BreakevenByIndex[strings.ToUpper(p.Arm.Call.Underlying)]
	if be <= 0 || p.Best < p.Entry+be {
		return p.Best - risk, fmt.Sprintf("trail %s pts below best %d", pointsText(risk), p.Best)
	}
	// Past breakeven: never below entry + buffer, and trail closer.
	if pct := s.cfg.TrailLockPct; pct > 0 && pct < 100 {
		risk = risk * pct / 100
	}
	floor := p.Entry + BreakevenBufferPaise
	if t := p.Best - risk; t > floor {
		return t, fmt.Sprintf("profit lock: trail %s pts below best %d", pointsText(risk), p.Best)
	}
	return floor, fmt.Sprintf("breakeven: best %d is %s pts above entry %d", p.Best, pointsText(p.Best-p.Entry), p.Entry)
}

// BreakevenBufferPaise is the breakeven stop's margin above our entry
// (₹0.50), so a trade stopped there covers its costs.
const BreakevenBufferPaise = 50

// pointsText writes paise as premium points: 1000 → "10", 750 → "7.50".
func pointsText(p int64) string {
	if p%100 == 0 {
		return strconv.FormatInt(p/100, 10)
	}
	return fmt.Sprintf("%d.%02d", p/100, p%100)
}

// gapPct is |price-ref| as a % of ref.
func gapPct(price, ref int64) int64 {
	d := price - ref
	if d < 0 {
		d = -d
	}
	return d * 100 / ref
}

// expire drops calls that waited longer than ArmFor.
func (s *TelegramSignal) expire(now time.Time) {
	kept := s.arms[:0]
	for _, a := range s.arms {
		if now.Sub(a.ArmedAt) > s.cfg.ArmFor {
			if m := s.missingLevels(a.Call); m != "" {
				s.drop(a, fmt.Sprintf("expired: no %s from the caller within %s (entry %d)", m, s.cfg.ArmFor, a.Call.TriggerPaise))
			} else if s.waitsActive(&a) && !a.Active {
				s.drop(a, fmt.Sprintf("expired: no Active from the caller within %s (entry %d)", s.cfg.ArmFor, a.Call.TriggerPaise))
			} else {
				s.drop(a, fmt.Sprintf("expired: no entry %d within %s", a.Call.TriggerPaise, s.cfg.ArmFor))
			}
			continue
		}
		kept = append(kept, a)
	}
	s.arms = kept
}

// capFor is the entry cap (premium paise above the call's entry) for c's
// underlying (or the channel's own cap, SetEntryCap); 0 = no cap
// (software trigger and chased order). A range
// call ("Range 60-63") counts the cap from the middle of its range, rounded
// up to a rupee (62 + 5 = 67), and never ends below the range top; with no
// cap configured it stays uncapped.
func (s *TelegramSignal) capFor(c model.TGSignal) int64 {
	v, ok := s.cfg.EntryCapByIndex[strings.ToUpper(c.Underlying)]
	if !ok {
		v = s.cfg.EntryCapPaise
	}
	if s.cfg.ChannelCapPaise > 0 {
		v = s.cfg.ChannelCapPaise // the dashboard's cap for this channel
	}
	if v > 0 && c.EntryHighPaise > c.TriggerPaise {
		mid := ((c.TriggerPaise+c.EntryHighPaise)/2 + 99) / 100 * 100
		return max(mid+v, c.EntryHighPaise) - c.TriggerPaise
	}
	return v
}

// triggerFor is the post a buy is timed from: the caller's Active, else the
// call itself when it buys within a few seconds of arriving. A buy on price
// came from a tick, not a post: no trigger.
func (a TGArm) triggerFor(now time.Time) (time.Time, int64) {
	if !a.TriggerAt.IsZero() {
		return a.TriggerAt, a.TriggerLagMS
	}
	if r := a.Call.ReceivedAt; !r.IsZero() && now.Sub(r) >= 0 && now.Sub(r) < 5*time.Second {
		return r, a.Call.RecvLagMS
	}
	return time.Time{}, 0
}

func (s *TelegramSignal) enter(a TGArm, price int64, now time.Time) *Signal {
	if a.LotSize > 0 {
		a.Qty = max(s.lotsFor(a.Call), 1) * a.LotSize
	}
	entry := price
	capP := s.capFor(a.Call)
	if capP > 0 {
		entry = a.Call.TriggerPaise // the exchange order's price; the fill corrects it (FillEntry)
	}
	p := &TGPosition{Arm: a, Entry: entry, SL: a.Call.SLPaise, Last: price, Best: price,
		Targets: append([]int64(nil), a.Call.Targets...), EnteredTS: now, Resting: capP > 0}
	p.setTrailRisk()
	p.Lots = s.lotsFor(a.Call)
	p.LotsLeft = p.Lots
	p.TargetHeld = s.targetsPending(a.Call, now)
	switch {
	case s.cfg.CallTargets && len(p.Targets) > 0:
		p.Target = p.Targets[0] // the last one once T1's lots are sold
	case s.cfg.TargetPct > 0:
		p.Target = entry * (100 + s.cfg.TargetPct) / 100
	}
	s.dropTargetsAtOrBelowEntry(p) // no-op while the capped order rests
	others := s.arms
	s.pos, s.arms = p, nil
	c := a.Call
	// One trade per channel: the other waiting calls end here, reported
	// as dropped so tgsignal closes their contexts and their contracts
	// are released.
	for _, o := range others {
		if o.Call.Key() != c.Key() {
			s.drop(o, fmt.Sprintf("dropped: call %s entered", c.Key()))
		}
	}
	s.event(c.Key(), "ENTERED", fmt.Sprintf("%s premium=%d sl=%d target=%d targets=%v lots=%d%s", a.FNOSymbol, price, p.SL, p.Target, p.Targets, p.Lots, enteredNote(c, p)))
	sig := &Signal{
		StrategyName: s.Name(),
		Action:       ActionBuy,
		Side:         c.Side(),
		Token:        a.IndexToken,
		Exchange:     a.IndexExchange,
		Qty:          s.qtyOf(a),
		Price:        price,
		FNOToken:     a.FNOToken,
		FNOSymbol:    a.FNOSymbol,
		Strike:       c.Strike,
		Lots:         p.Lots,
		Reason: fmt.Sprintf("TG ENTRY %s %d%s trigger=%d premium=%d sl=%d target=%d msg=%s src=%s",
			c.Underlying, c.Strike, c.OptionType, c.TriggerPaise, price, p.SL, p.Target, c.Key(), c.Source),
		SignalTS:    now,
		CallKey:     c.Key(),
		StopPaise:   p.SL,
		TargetPaise: s.orderTarget(p),
	}
	sig.TriggerAt, sig.TriggerLagMS = a.triggerFor(now)
	if cap := capP; cap > 0 {
		// On Active: a LIMIT at the cap, marketable now. On price: the
		// trigger too, so the exchange fires it if the premium dipped back.
		sig.EntryLimitPaise = c.TriggerPaise + cap
		if !s.waitsActive(&a) && !a.Active {
			sig.EntryTriggerPaise = c.TriggerPaise
		}
		sig.EntryExpiresAt = a.ArmedAt.Add(s.cfg.ArmFor)
	}
	return sig
}

// lotsFor is the trade size of call c: DefaultTargetLots when the caller
// gave no target, else Lots.
func (s *TelegramSignal) lotsFor(c model.TGSignal) int64 {
	if n := s.cfg.LotsByIndex[strings.ToUpper(c.Underlying)]; n > 0 {
		return n
	}
	if c.TargetsDefault && s.cfg.DefaultTargetLots > 0 {
		return s.cfg.DefaultTargetLots
	}
	return s.cfg.Lots
}

// targetsPending: c was published on the regex alone with default
// targets and the LLM may still send the caller's (TargetHold).
func (s *TelegramSignal) targetsPending(c model.TGSignal, now time.Time) bool {
	return s.cfg.TargetHold > 0 && c.TargetsDefault && c.Source == "REGEX_FIRST" &&
		!c.PublishedAt.IsZero() && now.Before(c.PublishedAt.Add(s.cfg.TargetHold))
}

// enteredNote marks the ENTERED event of a trade on default targets.
func enteredNote(c model.TGSignal, p *TGPosition) string {
	switch {
	case p.TargetHeld:
		return " (default targets, held for the LLM's)"
	case c.TargetsDefault:
		return " (default targets)"
	}
	return ""
}

// setTargets gives the waiting call or the open trade the targets the LLM
// read from the call (the pattern read found none or fewer). Targets at or
// below the entry are left out; the rest are used exactly as sent (no
// late-fill shift). A held trade after T1 only changes where the rest
// rides to. The caller holds s.mu.
func (s *TelegramSignal) setTargets(held bool, armIdx int, targets []int64) (*Signal, string, error) {
	var c *model.TGSignal
	if held {
		c = &s.pos.Arm.Call
	} else {
		c = &s.arms[armIdx].Call
	}
	var t []int64
	for _, v := range targets {
		if v > c.TriggerPaise {
			t = append(t, v)
		}
	}
	if len(t) == 0 {
		return nil, "", fmt.Errorf("targets %v not above entry %d", targets, c.TriggerPaise)
	}
	old := append([]int64(nil), c.Targets...)
	c.Targets, c.TargetsDefault = append([]int64(nil), t...), false
	if held {
		p := s.pos
		p.TargetHeld = false
		switch {
		case p.T1Done:
			p.Targets = append([]int64(nil), t...)
			if s.cfg.CallTargets {
				p.Target = t[len(t)-1]
			}
		default:
			oldT1 := int64(0)
			if len(p.Targets) > 0 {
				oldT1 = p.Targets[0]
			}
			p.Targets = append([]int64(nil), t...)
			if s.cfg.CallTargets && (p.Target == oldT1 || p.Target == 0) {
				p.Target = p.Targets[0]
			}
		}
		s.dropTargetsAtOrBelowEntry(p)
	}
	s.event(c.Key(), TGTargetsSet, fmt.Sprintf("targets %v (were %v)", t, old))
	return nil, TGTargetsSet, nil
}

// modifyEntry gives a waiting call the caller's new entry. The stop and
// default targets move by the same amount, so the call keeps its risk;
// the caller's targets stay, then the message's own targets (if any)
// replace them, checked against the new entry. A call already bought (or
// with its entry order out) keeps its levels. The caller holds s.mu.
func (s *TelegramSignal) modifyEntry(held bool, armIdx int, f model.TGFollowUp) (*Signal, string, error) {
	if held {
		return nil, "", fmt.Errorf("entry %d: call already bought, levels kept", f.NewEntryPaise)
	}
	a := &s.arms[armIdx]
	c := &a.Call
	shift := f.NewEntryPaise - c.TriggerPaise
	oldEntry, oldSL := c.TriggerPaise, c.SLPaise
	c.TriggerPaise = f.NewEntryPaise
	if c.EntryHighPaise > 0 {
		c.EntryHighPaise += shift // the range keeps its width
	}
	c.SLPaise = max(c.SLPaise+shift, 5)
	if shift > 0 {
		a.AboveSL = a.Last > c.SLPaise
	}
	a.StopNoted = false
	detail := fmt.Sprintf("caller %s: entry %d→%d, stop %d→%d", f.Key(), oldEntry, c.TriggerPaise, oldSL, c.SLPaise)
	if c.TargetsDefault && len(c.Targets) > 0 {
		old := append([]int64(nil), c.Targets...)
		for i := range c.Targets {
			c.Targets[i] += shift
		}
		detail += fmt.Sprintf(", default targets %v→%v", old, c.Targets)
	} else if kept := above(c.Targets, c.TriggerPaise); len(kept) > 0 && len(kept) < len(c.Targets) {
		detail += fmt.Sprintf(", targets %v→%v (at or below the new entry dropped)", c.Targets, kept)
		c.Targets = kept
	}
	s.event(c.Key(), TGEntryModified, detail)
	if len(f.Targets) == 0 {
		return nil, TGEntryModified, nil
	}
	if _, _, err := s.setTargets(false, armIdx, f.Targets); err != nil {
		s.event(c.Key(), TGEntryModified, "targets of the message not used: "+err.Error())
		return nil, TGEntryModified, nil // the entry stands
	}
	return nil, TGEntryModified + "+" + TGTargetsSet, nil
}

// above keeps the values above entry.
func above(vals []int64, entry int64) []int64 {
	var out []int64
	for _, v := range vals {
		if v > entry {
			out = append(out, v)
		}
	}
	return out
}

// rebaseLevels moves a call's stop, and its default targets, by the gap
// between where we buy (price, below the stop) and the call's entry, so
// the trade keeps the call's distances. The caller holds s.mu.
func (s *TelegramSignal) rebaseLevels(a *TGArm, price int64) {
	c := &a.Call
	shift := c.TriggerPaise - price
	oldSL := c.SLPaise
	c.SLPaise -= shift
	if c.SLPaise <= 0 {
		c.SLPaise = 5
	}
	detail := fmt.Sprintf("Active at premium %d, at or below stop %d: stop %d→%d", price, oldSL, oldSL, c.SLPaise)
	if c.TargetsDefault && len(c.Targets) > 0 {
		old := append([]int64(nil), c.Targets...)
		for i := range c.Targets {
			c.Targets[i] -= shift
		}
		detail += fmt.Sprintf(", default targets %v→%v", old, c.Targets)
	}
	detail += fmt.Sprintf(" (same distance from entry %d)", c.TriggerPaise)
	s.event(c.Key(), TGRebased, detail)
}

// partialDue: price reached the first target and part of the lots is
// still to be sold there. Needs a later target for the rest.
func (s *TelegramSignal) partialDue(p *TGPosition, price int64) bool {
	n := s.cfg.T1ExitLots
	return !p.Resting && s.cfg.CallTargets && !s.exitAllAtT1(p) && !p.T1Done && n > 0 && p.LotsLeft > n && len(p.Targets) > 1 && price >= p.Targets[0]
}

// partialExit sells T1ExitLots at the first target and keeps the rest
// open for the last target. The caller holds s.mu.
func (s *TelegramSignal) partialExit(p *TGPosition, price int64) *Signal {
	n := s.cfg.T1ExitLots
	p.T1Done = true
	p.LotsLeft -= n
	last := p.Targets[len(p.Targets)-1]
	if p.Target == p.Targets[0] { // not changed by hand
		p.Target = last
	}
	reason := fmt.Sprintf("TG T1 premium=%d t1=%d entry=%d: sell %d of %d lots, rest to %d", price, p.Targets[0], p.Entry, n, p.Lots, p.Target)
	s.event(p.Arm.Call.Key(), TGPartialExit, reason)
	sig := s.exitSignal(p, reason)
	sig.ExitLots = n
	sig.ExitAtPaise, sig.ExitKind = p.Targets[0], ExitAtTarget
	return sig
}

// orderTarget is the target the exchange order switches to: the last of
// the caller's targets when T1 sells only part (a real position is not
// split, so it rides to the last), else the trade's target. The caller
// holds s.mu.
func (s *TelegramSignal) orderTarget(p *TGPosition) int64 {
	if p.TargetHeld {
		return 0
	}
	if s.cfg.CallTargets && !s.exitAllAtT1(p) && len(p.Targets) > 1 {
		return p.Targets[len(p.Targets)-1]
	}
	return p.Target
}

// exitAllAtT1: p sells whole at its first target (ExitAllAtT1, or a
// one-lot trade, which cannot be split).
func (s *TelegramSignal) exitAllAtT1(p *TGPosition) bool {
	return s.cfg.ExitAllAtT1 || p.Lots == 1
}

// dropTargetsAtOrBelowEntry removes the targets at or below the trade's
// entry (a fill above T1): such a target would exit at once, at a loss,
// and the real LIMIT SELL below the price would fill at once. The order
// target moves to the next target left, or to none. The caller holds s.mu.
func (s *TelegramSignal) dropTargetsAtOrBelowEntry(p *TGPosition) {
	if p == nil || p.Entry <= 0 || p.Resting {
		return
	}
	var kept []int64
	for _, v := range p.Targets {
		if v > p.Entry {
			kept = append(kept, v)
		}
	}
	if len(kept) == len(p.Targets) && (p.Target == 0 || p.Target > p.Entry) {
		return
	}
	oldTargets, oldTarget := append([]int64(nil), p.Targets...), p.Target
	p.Targets = kept
	if p.Target > 0 && p.Target <= p.Entry {
		p.Target = 0
		if s.cfg.CallTargets && len(kept) > 0 {
			p.Target = kept[0]
			if p.T1Done {
				p.Target = kept[len(kept)-1]
			}
		}
	}
	s.event(p.Arm.Call.Key(), TGTargetsSet, fmt.Sprintf("entry %d is at or above targets: targets %v→%v, target %d→%d",
		p.Entry, oldTargets, p.Targets, oldTarget, p.Target))
}

// ExitLevels is the open trade's stop and the target its exchange order
// switches to (0, 0 with no trade).
func (s *TelegramSignal) ExitLevels() (stop, target int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pos == nil {
		return 0, 0
	}
	return s.pos.SL, s.orderTarget(s.pos)
}

// exitEvent reports the end of p. An entry order that never filled was
// not a trade: its exit only withdraws the order (or sells what filled
// just before; stratengine then reports FILLED and EXIT). The caller holds
// s.mu.
func (s *TelegramSignal) exitEvent(p *TGPosition, reason string) {
	if p.Resting {
		s.event(p.Arm.Call.Key(), "ENTRY_REFUSED", "not filled: "+reason)
		return
	}
	s.event(p.Arm.Call.Key(), "EXIT", reason)
}

// exit closes s.pos; the caller holds s.mu.
func (s *TelegramSignal) exit(reason string) *Signal {
	p := s.pos
	s.pos = nil
	return s.exitSignal(p, reason)
}

// exitSignal is the EXIT for p (all lots held unless ExitLots is set).
func (s *TelegramSignal) exitSignal(p *TGPosition, reason string) *Signal {
	return &Signal{
		StrategyName:  s.Name(),
		Action:        ActionExit,
		Side:          p.Arm.Call.Side(),
		Token:         p.Arm.IndexToken,
		Exchange:      p.Arm.IndexExchange,
		Qty:           s.qtyOf(p.Arm),
		EntryFNOPrice: p.Entry,
		FNOToken:      p.Arm.FNOToken,
		FNOSymbol:     p.Arm.FNOSymbol,
		Reason:        reason,
		CallKey:       p.Arm.Call.Key(),
	}
}
