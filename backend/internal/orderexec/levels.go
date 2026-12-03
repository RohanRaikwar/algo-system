package orderexec

import (
	"fmt"
	"log"
	"time"

	"trading-systemv1/internal/model"
)

// Exit levels of a real position (Telegram trades): its one resting
// exchange order is a STOPLOSS_LIMIT SELL at the strategy's stop
// (OrderRecord.StopPaise), moved up with it (MoveStop), so a stop fills at
// the exchange the instant the price hits it. Angel has no OCO, so a
// target cannot rest beside it; instead, when the price comes within
// targetNear of the target, the same order is changed into a LIMIT SELL at
// the target (TargetMode), so a quick touch fills there too, and changed
// back into the stop when the price falls targetBack below the target. In
// TargetMode the strategy still watches the stop: its exit modifies the
// same order into a marketable SELL (exitByStopModify).

const (
	targetNear = 200 // paise below the target that switch the order to it
	targetBack = 300 // paise below the target that switch it back to the stop
)

// switchMinGap spaces two switches of one position (Angel's order rate).
var switchMinGap = 2 * time.Second

// levelWatch is one real position whose order may switch to its target.
// Fields are guarded by oe.mu.
type levelWatch struct {
	posKey     string
	token      string
	target     int64
	targetMode bool
	busy       bool
	last       time.Time
}

// due reports whether price calls for a switch, and to which side; it
// marks the watch busy when it does. Caller holds oe.mu.
func (w *levelWatch) due(price int64, now time.Time) (toTarget, ok bool) {
	if w.busy || w.target <= 0 || price <= 0 || now.Sub(w.last) < switchMinGap {
		return false, false
	}
	switch {
	case !w.targetMode && price >= w.target-targetNear:
		toTarget = true
	case w.targetMode && price <= w.target-targetBack:
		toTarget = false
	default:
		return false, false
	}
	w.busy, w.last = true, now
	return toTarget, true
}

// stopLevels is the trigger and limit of a stop order for rec: the
// strategy's stop when it is below the entry or below the last price (a
// stop trailed to breakeven or above it), else the configured distance
// below the entry. Falling back for a trailed stop would lower the
// exchange stop, which must never happen.
func (oe *OrderExecutor) stopLevels(rec OrderRecord) (trigger, limit int64) {
	tick := oe.tickPaise()
	ltp := oe.GetLTP(rec.Token)
	if rec.StopPaise > 0 && (rec.StopPaise < rec.Price || (ltp > 0 && rec.StopPaise < ltp)) {
		trigger = ceilTick(rec.StopPaise, tick)
		limit = floorTick(trigger-paperStopBand, tick)
		if limit <= 0 {
			limit = trigger
		}
		return trigger, limit
	}
	return gttStopLossPaise(rec.Price, oe.cfg.FNOStopLossPaise, tick)
}

// modifyToStop changes a resting order back into the stop-limit SELL at
// trigger/limit.
func (oe *OrderExecutor) modifyToStop(orderID, symbol, token string, qty, trigger, limit int64) error {
	api := oe.brokerAPI()
	if api == nil {
		return errNoSession
	}
	res, err := api.ModifyOrder(map[string]any{
		"variety":       stopVariety,
		"orderid":       orderID,
		"ordertype":     "STOPLOSS_LIMIT",
		"producttype":   oe.cfg.FNOProductType,
		"duration":      "DAY",
		"quantity":      fmt.Sprintf("%d", qty),
		"tradingsymbol": symbol,
		"symboltoken":   token,
		"exchange":      oe.exchangeFor(symbol),
		"price":         paiseToRupees(limit),
		"triggerprice":  paiseToRupees(trigger),
	})
	if err != nil {
		return err
	}
	if !statusOK(res) {
		return fmt.Errorf("modify refused: %v", res)
	}
	return nil
}

// watchLevels starts (or updates) the target switch of a real position
// with a resting order and a target. Caller holds the position lock.
func (oe *OrderExecutor) watchLevels(posKey string, rec OrderRecord) {
	oe.mu.Lock()
	defer oe.mu.Unlock()
	if !rec.Real || rec.SLOrderID == "" || rec.TargetPaise <= 0 || rec.Token == "" {
		delete(oe.watch, posKey)
		return
	}
	// Keyed by position: two positions on one contract each keep their
	// own target switch.
	w := oe.watch[posKey]
	if w == nil || w.token != rec.Token {
		w = &levelWatch{posKey: posKey, token: rec.Token}
		oe.watch[posKey] = w
	}
	w.target, w.targetMode = rec.TargetPaise, rec.TargetMode
}

// unwatchLevels ends the target switch of posKey.
func (oe *OrderExecutor) unwatchLevels(posKey string) {
	oe.mu.Lock()
	defer oe.mu.Unlock()
	delete(oe.watch, posKey)
}

// switchTarget changes posKey's resting order into the target LIMIT
// (toTarget) or back into the stop.
func (oe *OrderExecutor) switchTarget(posKey string, toTarget bool) {
	kl := oe.keyLock(posKey)
	kl.Lock()
	defer kl.Unlock()
	defer func() {
		oe.mu.Lock()
		for _, w := range oe.watch {
			if w.posKey == posKey {
				w.busy = false
			}
		}
		oe.mu.Unlock()
	}()
	rec, ok := oe.entry(posKey)
	if !ok || !rec.Real || rec.Pending || rec.SLOrderID == "" || rec.ExitOrderID != "" || rec.TargetPaise <= 0 || rec.TargetMode == toTarget {
		return
	}
	start := time.Now()
	var err error
	what := ""
	if toTarget {
		price := floorTick(rec.TargetPaise, oe.tickPaise())
		err = oe.modifyOrder(rec.SLOrderID, stopVariety, rec.Symbol, rec.Token, "LIMIT", rec.Quantity, price)
		what = fmt.Sprintf("LIMIT SELL at target %d", price)
	} else {
		trigger, limit := oe.stopLevels(rec)
		err = oe.modifyToStop(rec.SLOrderID, rec.Symbol, rec.Token, rec.Quantity, trigger, limit)
		what = fmt.Sprintf("stop %d (limit %d)", trigger, limit)
	}
	if err != nil {
		// Filled meanwhile, or refused: the sweep and the push settle it.
		log.Printf("%s 🎯 %s order %s not changed to %s: %v", oe.logPrefix(), posKey, rec.SLOrderID, what, err)
		return
	}
	oe.updateEntry(posKey, func(r *OrderRecord) { r.TargetMode = toTarget })
	oe.mu.Lock()
	for _, w := range oe.watch {
		if w.posKey == posKey {
			w.targetMode = toTarget
		}
	}
	oe.mu.Unlock()
	log.Printf("%s 🎯 %s order %s changed to %s in %dms", oe.logPrefix(), posKey, rec.SLOrderID, what, time.Since(start).Milliseconds())
	oe.persistLevels(posKey)
}

// MoveStop raises the stop of sig's position to stop (never lowers it).
// A real position's resting stop order is modified at once; in TargetMode
// the new stop is kept for when the order switches back. Paper positions
// only remember it.
func (oe *OrderExecutor) MoveStop(sig model.Signal, stop int64) {
	posKey := oe.positionKey(sig)
	kl := oe.keyLock(posKey)
	kl.Lock()
	defer kl.Unlock()
	rec, ok := oe.entry(posKey)
	if !ok || stop <= rec.StopPaise {
		return
	}
	old := rec.StopPaise
	rec.StopPaise = stop
	if !rec.Real || rec.Pending || rec.SLOrderID == "" || rec.ExitOrderID != "" || rec.TargetMode {
		oe.updateEntry(posKey, func(r *OrderRecord) { r.StopPaise = stop })
		return
	}
	if ltp := oe.GetLTP(rec.Token); ltp > 0 && stop >= ltp {
		// At or above the price: a stop there would fire at once. The
		// strategy's own stop exit handles this tick.
		oe.updateEntry(posKey, func(r *OrderRecord) { r.StopPaise = stop })
		return
	}
	trigger, limit := oe.stopLevels(rec)
	start := time.Now()
	if err := oe.modifyToStop(rec.SLOrderID, rec.Symbol, rec.Token, rec.Quantity, trigger, limit); err != nil {
		log.Printf("%s 🛡️  stop %s for %s not moved %d→%d: %v", oe.logPrefix(), rec.SLOrderID, posKey, old, stop, err)
		return
	}
	oe.updateEntry(posKey, func(r *OrderRecord) { r.StopPaise = stop })
	log.Printf("%s 🛡️  STOP moved %s: %d→%d (trigger %d limit %d) in %dms", oe.logPrefix(), posKey, old, stop, trigger, limit, time.Since(start).Milliseconds())
	oe.persistLevels(posKey)
}

// LowerStopAfterFill moves the stop of a just-filled position down to
// stop, once: an entry filled below the call's entry keeps the call's
// risk from our buy price. Every other stop change goes through MoveStop
// (up only). Nothing moves once an exit is out, the order rests at the
// target, or the stop would be at or above the price. A broker refusal
// keeps the higher stop.
func (oe *OrderExecutor) LowerStopAfterFill(sig model.Signal, stop int64) {
	posKey := oe.positionKey(sig)
	kl := oe.keyLock(posKey)
	kl.Lock()
	defer kl.Unlock()
	rec, ok := oe.entry(posKey)
	if !ok || stop <= 0 || stop >= rec.StopPaise || rec.StopLowered || rec.Pending || rec.ExitOrderID != "" || rec.TargetMode {
		return
	}
	if ltp := oe.GetLTP(rec.Token); ltp > 0 && stop >= ltp {
		return
	}
	old := rec.StopPaise
	rec.StopPaise, rec.StopLowered = stop, true
	if !rec.Real || rec.SLOrderID == "" {
		oe.updateEntry(posKey, func(r *OrderRecord) { r.StopPaise, r.StopLowered = stop, true })
		return
	}
	trigger, limit := oe.stopLevels(rec)
	start := time.Now()
	if err := oe.modifyToStop(rec.SLOrderID, rec.Symbol, rec.Token, rec.Quantity, trigger, limit); err != nil {
		log.Printf("%s 🛡️  stop %s for %s not lowered %d→%d after fill: %v", oe.logPrefix(), rec.SLOrderID, posKey, old, stop, err)
		return
	}
	oe.updateEntry(posKey, func(r *OrderRecord) { r.StopPaise, r.StopLowered = stop, true })
	log.Printf("%s 🛡️  STOP lowered after fill %s: %d→%d (trigger %d limit %d) in %dms", oe.logPrefix(), posKey, old, stop, trigger, limit, time.Since(start).Milliseconds())
	oe.persistLevels(posKey)
}

// SetTarget changes the target sig's position switches to.
func (oe *OrderExecutor) SetTarget(sig model.Signal, target int64) {
	posKey := oe.positionKey(sig)
	kl := oe.keyLock(posKey)
	kl.Lock()
	defer kl.Unlock()
	rec, ok := oe.entry(posKey)
	if !ok || target <= 0 || target == rec.TargetPaise {
		return
	}
	rec.TargetPaise = target
	oe.updateEntry(posKey, func(r *OrderRecord) { r.TargetPaise = target })
	if rec.Real && rec.TargetMode && rec.SLOrderID != "" {
		price := floorTick(target, oe.tickPaise())
		if err := oe.modifyOrder(rec.SLOrderID, stopVariety, rec.Symbol, rec.Token, "LIMIT", rec.Quantity, price); err != nil {
			log.Printf("%s 🎯 %s target order not moved to %d: %v", oe.logPrefix(), posKey, price, err)
		}
	}
	oe.watchLevels(posKey, rec)
}

// persistLevels saves the executor state after a level change, so a
// restart knows where the resting order is. Off the tick path.
func (oe *OrderExecutor) persistLevels(posKey string) {
	if err := oe.persistIntentNow(); err != nil {
		log.Printf("%s ⚠️  levels of %s not persisted (%v)", oe.logPrefix(), posKey, err)
	}
}

// exitAtTarget handles a strategy's target exit of a real position: its
// resting order becomes (or stays) a LIMIT SELL at the target, and nothing
// is sold at market, so the exit fills at the target or not at all; the
// watch turns it back into the stop if the price falls away. False when
// the order could not be changed (filled or cancelled meanwhile): the
// normal exit path settles it. Caller holds the position lock.
func (oe *OrderExecutor) exitAtTarget(posKey string, rec OrderRecord, target int64) bool {
	price := floorTick(target, oe.tickPaise())
	if !(rec.TargetMode && floorTick(rec.TargetPaise, oe.tickPaise()) == price) {
		start := time.Now()
		if err := oe.modifyOrder(rec.SLOrderID, stopVariety, rec.Symbol, rec.Token, "LIMIT", rec.Quantity, price); err != nil {
			log.Printf("%s 🎯 target exit %s: order %s not changed to LIMIT %d (%v) — normal exit", oe.logPrefix(), posKey, rec.SLOrderID, price, err)
			return false
		}
		log.Printf("%s 🎯 target exit %s: order %s rests as LIMIT SELL at %d in %dms (no market sell)", oe.logPrefix(), posKey, rec.SLOrderID, price, time.Since(start).Milliseconds())
	} else {
		log.Printf("%s 🎯 target exit %s: LIMIT SELL already rests at %d", oe.logPrefix(), posKey, price)
	}
	oe.updateEntry(posKey, func(r *OrderRecord) { r.TargetMode, r.TargetPaise = true, target })
	rec.TargetMode, rec.TargetPaise = true, target
	oe.watchLevels(posKey, rec)
	oe.persistLevels(posKey)
	return true
}
