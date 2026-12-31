package orderexec

import (
	"fmt"
	"log"
	"sync"
	"time"

	"trading-systemv1/internal/model"
)

// Resting entries: a signal that carries EntryLimitPaise (Telegram calls)
// is bought with one order that rests at the exchange instead of a chased
// marketable LIMIT:
//
//   - LTP below EntryTriggerPaise (or unknown): a STOPLOSS_LIMIT BUY, so the
//     exchange fires it at the trigger with no software in between, and it
//     fills at most at the limit.
//   - LTP at or above the trigger: a NORMAL LIMIT at the limit.
//
// The order is never re-priced above the limit. The entry stays Pending
// (blocks a second BUY) and is settled by the order-status push or the
// background poll; the order worker does not wait for the fill. An exit,
// or EntryExpiresAt, cancels an unfilled resting entry; a partial fill is
// kept and sold by the deferred exit.

// restingEntry reports whether sig is a BUY with an exchange-side entry.
func restingEntry(sig model.Signal) bool { return sig.EntryLimitPaise > 0 }

// restingOrderSpec is a resting entry's LIMIT price and, for a stop entry,
// its trigger (0 = plain LIMIT). The limit is floored to the tick so it
// never exceeds the signal's cap; the trigger is raised to the tick.
func (oe *OrderExecutor) restingOrderSpec(sig model.Signal, ltp int64) (limit, trigger int64) {
	tick := oe.tickPaise()
	limit = floorTick(sig.EntryLimitPaise, tick)
	if sig.EntryTriggerPaise > 0 && (ltp <= 0 || ltp < sig.EntryTriggerPaise) {
		trigger = ceilTick(sig.EntryTriggerPaise, tick)
		if limit < trigger {
			limit = trigger
		}
	}
	return limit, trigger
}

// entryVariety is the Angel variety of an entry order.
func entryVariety(trigger int64) string {
	if trigger > 0 {
		return stopVariety
	}
	return "NORMAL"
}

// SetEntryDropListener registers fn, called when a resting entry ends
// without a fill (cancelled, expired, rejected) or a paper resting entry
// is refused above its limit, so the strategy can forget the position. fn
// must not block.
func (oe *OrderExecutor) SetEntryDropListener(fn func(sig model.Signal, reason string)) {
	oe.mu.Lock()
	oe.onEntryDrop = fn
	oe.mu.Unlock()
}

func (oe *OrderExecutor) notifyEntryDropped(sig model.Signal, reason string) {
	oe.mu.RLock()
	fn := oe.onEntryDrop
	oe.mu.RUnlock()
	if fn != nil {
		fn(sig, reason)
	}
}

// cancelResting asks the broker to cancel a resting entry that has not
// filled. The outcome (cancelled, or filled first) settles through the
// push or the background poll. Caller holds the position lock.
func (oe *OrderExecutor) cancelResting(posKey, why string) {
	rec, ok := oe.entry(posKey)
	if !ok || !rec.Real || !rec.Pending || !rec.Resting || rec.OrderID == "" {
		return
	}
	api := oe.brokerAPI()
	if api == nil {
		oe.alertf("resting BUY %s for %s cannot be cancelled (%s): no broker session — cancel it in Angel One", rec.OrderID, posKey, why)
		return
	}
	variety := rec.Variety
	if variety == "" {
		variety = "NORMAL"
	}
	if res, err := api.CancelOrder(rec.OrderID, variety); err != nil || !statusOK(res) {
		msg := fmt.Sprint(err, res)
		if !orderAlreadyDone(msg) {
			oe.alertf("resting BUY %s for %s not cancelled (%s): %s — check Angel One", rec.OrderID, posKey, why, msg)
		}
		return
	}
	log.Printf("%s ✋ resting BUY %s for %s cancel sent (%s)", oe.logPrefix(), rec.OrderID, posKey, why)
}

// expireRestingAt cancels the resting entry orderID of posKey at at, if it
// is still unfilled then.
func (oe *OrderExecutor) expireRestingAt(posKey, orderID string, at time.Time) {
	if at.IsZero() {
		return
	}
	time.AfterFunc(time.Until(at), func() {
		kl := oe.keyLock(posKey)
		kl.Lock()
		defer kl.Unlock()
		if rec, ok := oe.entry(posKey); ok && rec.Pending && rec.OrderID == orderID {
			oe.cancelResting(posKey, "entry window ended")
		}
	})
}

// followResting tracks a placed resting entry until it settles. Caller
// holds the position lock.
func (oe *OrderExecutor) followResting(sig model.Signal, posKey string, rec OrderRecord) {
	oe.storeEntry(sig, rec)
	oe.followOrder(posKey, "resting BUY "+rec.OrderID, rec.OrderID, matchByID(rec.OrderID), func(oid string, f fillResult) {
		oe.onBuySettled(sig, oid, f)
	}, nil, false)
	oe.expireRestingAt(posKey, rec.OrderID, rec.RestUntil)
}

// paperRestingFill is a paper resting entry's fill: the trigger when the
// price is still below it (the exchange would fire there), else the paper
// fill. ok is false when that is above the limit (no fill).
func (oe *OrderExecutor) paperRestingFill(sig model.Signal, token string, ltp int64) (int64, bool) {
	limit, trigger := oe.restingOrderSpec(sig, ltp)
	fill := oe.paperFill("BUY", token, ltp)
	if trigger > 0 {
		fill = trigger
	}
	return fill, fill > 0 && fill <= limit
}

// paperRestPoll is how often a waiting paper resting BUY checks the price.
var paperRestPoll = 500 * time.Millisecond

// restPaper records a paper resting BUY whose price is above its limit as
// Pending (it blocks a second BUY) and waits for the price to come back,
// like the real LIMIT resting at the exchange. Caller holds the position
// lock.
func (oe *OrderExecutor) restPaper(sig model.Signal, posKey, token, symbol, key string, qty, lot, price int64) {
	limit, _ := oe.restingOrderSpec(sig, 0)
	oe.setPositionInstrument(sig, token, symbol)
	rec := OrderRecord{
		OrderID:       fmt.Sprintf("PAPER_%s_BUY_%d", sig.StrategyName, time.Now().UnixMilli()),
		ClientOrderID: key,
		Symbol:        symbol,
		Token:         token,
		Side:          "BUY",
		Quantity:      qty,
		LotSize:       lot,
		Price:         limit, // the limit while it waits; the fill once filled
		Timestamp:     time.Now(),
		StrategyName:  sig.StrategyName,
		PositionSide:  string(sig.Side),
		IndexToken:    sig.Token,
		IndexExchange: sig.Exchange,
		Pending:       true,
		Resting:       true,
		RestUntil:     sig.EntryExpiresAt,
	}
	oe.mu.Lock()
	oe.entryOrders[posKey] = rec
	oe.mu.Unlock()
	log.Printf("%s 📋 paper resting BUY %s waits: price %d above limit %d, until %s", oe.logPrefix(), symbol, price, limit, rec.RestUntil.Format("15:04:05"))
	go oe.waitPaperResting(sig, posKey, rec.OrderID, paperRestPoll)
}

// waitPaperResting fills a waiting paper resting BUY at the first price at
// or below its limit, or drops it when its window ends. It stops when the
// entry is gone (an exit withdrew it).
func (oe *OrderExecutor) waitPaperResting(sig model.Signal, posKey, orderID string, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for range t.C {
		if oe.paperRestStep(sig, posKey, orderID, time.Now()) {
			return
		}
	}
}

// paperRestStep checks a waiting paper resting BUY once; true = done.
func (oe *OrderExecutor) paperRestStep(sig model.Signal, posKey, orderID string, now time.Time) bool {
	kl := oe.keyLock(posKey)
	kl.Lock()
	defer kl.Unlock()
	rec, ok := oe.entry(posKey)
	if !ok || rec.Real || !rec.Pending || rec.OrderID != orderID {
		return true
	}
	ltp := oe.GetLTP(rec.Token)
	fill := oe.paperFill("BUY", rec.Token, ltp)
	if fill > 0 && fill <= rec.Price {
		oe.updateEntry(posKey, func(r *OrderRecord) {
			r.Pending, r.Resting, r.RestUntil, r.Price = false, false, time.Time{}, fill
		})
		log.Printf("%s 📋 paper resting BUY %s filled at %d (limit %d)", oe.logPrefix(), rec.Symbol, fill, rec.Price)
		oe.reportFill(sig, "BUY", fill, rec.Quantity, false)
		return true
	}
	if !now.Before(rec.RestUntil) {
		oe.dropEntry(sig)
		why := fmt.Sprintf("paper resting BUY %s not filled within the window: last price %d above limit %d", rec.Symbol, fill, rec.Price)
		log.Printf("%s 📋 %s", oe.logPrefix(), why)
		oe.notifyEntryDropped(sig, why)
		return true
	}
	return false
}

// paperStopBand is how far below its trigger a stop-limit SELL still
// fills (its limit): the band of the exchange stop order (placeStop).
const paperStopBand = 50

// paperLevelFill is a paper exit's fill when the strategy exited at a
// level, as the resting order would fill: a target LIMIT at the target; a
// stop at its trigger while the price is still inside the stop's limit
// band, else (the price gapped through) at the market fill. Other exits
// keep the market fill.
func paperLevelFill(sig model.Signal, ltp, market int64) int64 {
	at := sig.ExitAtPaise
	switch {
	case at <= 0:
		return market
	case sig.ExitKind == "target":
		return at
	case sig.ExitKind == "stop" && ltp > 0 && ltp >= at-paperStopBand:
		return at
	}
	return market
}

// adoptUnknownResting wraps match for a resting entry whose placement
// outcome was unknown: the first time its order shows in the book, the
// entry records the order id, and the order is cancelled at once (an exit
// came meanwhile, or the window ended) or at the end of its window.
// Without this the order could rest past its window untracked.
func (oe *OrderExecutor) adoptUnknownResting(posKey string, match func(map[string]any) (map[string]any, bool)) func(map[string]any) (map[string]any, bool) {
	var once sync.Once
	return func(book map[string]any) (map[string]any, bool) {
		row, ok := match(book)
		if !ok {
			return row, ok
		}
		oid := toStr(row["orderid"])
		if oid == "" || parseFillRow(row).terminal() {
			return row, ok
		}
		once.Do(func() {
			go func() {
				kl := oe.keyLock(posKey)
				kl.Lock()
				defer kl.Unlock()
				rec, found := oe.entry(posKey)
				if !found || !rec.Pending || !rec.Resting || rec.OrderID != "" {
					return
				}
				oe.updateEntry(posKey, func(r *OrderRecord) { r.OrderID = oid })
				switch {
				case rec.ExitRequested:
					oe.cancelResting(posKey, "exit asked while the entry was unknown")
				case !rec.RestUntil.IsZero() && !time.Now().Before(rec.RestUntil):
					oe.cancelResting(posKey, "entry window ended")
				default:
					oe.expireRestingAt(posKey, oid, rec.RestUntil)
				}
			}()
		})
		return row, ok
	}
}
