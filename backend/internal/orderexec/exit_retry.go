package orderexec

import (
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"trading-systemv1/internal/model"
)

// A real exit must happen: the strategy went flat on its exit signal, so
// nothing else sells the position before the end of the day. A SELL still
// open at the broker keeps following the price (keepSellMoving); one that
// failed is sent again until the market closes (scheduleExitRetry).

// exitRetryDelays is the quick phase of resending a failed exit: every 2 s
// for 2 minutes. After it, a retry follows every exitRetrySlow.
var (
	exitRetryDelays = func() []time.Duration {
		d := make([]time.Duration, 60)
		for i := range d {
			d[i] = 2 * time.Second
		}
		return d
	}()
	exitRetrySlow = 15 * time.Second
	// sellRepriceEvery spaces the re-prices of a SELL still open.
	sellRepriceEvery = 2 * time.Second
)

// deepSellPct is how far under the bid a SELL that would not fill is priced.
const deepSellPct = 5

// exitRetry is one position's failed exit being sent again. dropEntry
// removes it, which also disarms its timer.
type exitRetry struct {
	n       int  // resends scheduled so far
	waiting bool // a timer is running
	flat    bool // the last positions reading said flat
	// lost are the ordertags of SELLs given up on as never arrived: one can
	// still show up, and must then not be sent again.
	lost []string
}

// SetMarketOpen registers fn, which tells whether orders can still trade:
// exit retries and re-prices end when it says no.
func (oe *OrderExecutor) SetMarketOpen(fn func() bool) {
	oe.mu.Lock()
	oe.marketOpen = fn
	oe.mu.Unlock()
}

func (oe *OrderExecutor) marketClosed() bool {
	oe.mu.RLock()
	fn := oe.marketOpen
	oe.mu.RUnlock()
	return fn != nil && !fn()
}

// exitAlertf alerts about a failing exit once: while it is being sent
// again, the same trouble is only logged.
func (oe *OrderExecutor) exitAlertf(posKey, format string, args ...any) {
	oe.mu.RLock()
	r := oe.exitRetries[posKey]
	retrying := r != nil && r.n > 0
	oe.mu.RUnlock()
	if retrying {
		log.Printf("%s ⚠️  %s", oe.logPrefix(), fmt.Sprintf(format, args...))
		return
	}
	oe.alertf(format, args...)
}

// scheduleExitRetry sends the exit of sig's position again after the next
// delay. One timer runs per position, and it ends with the position.
func (oe *OrderExecutor) scheduleExitRetry(sig model.Signal) {
	posKey := oe.positionKey(sig)
	oe.mu.Lock()
	r := oe.exitRetries[posKey]
	if r == nil {
		r = &exitRetry{}
		oe.exitRetries[posKey] = r
	}
	if r.waiting {
		oe.mu.Unlock()
		return
	}
	delay := exitRetrySlow
	if r.n < len(exitRetryDelays) {
		delay = exitRetryDelays[r.n]
	}
	quickOver := r.n == len(exitRetryDelays)
	r.n++
	r.waiting = true
	n := r.n
	oe.mu.Unlock()

	if quickOver {
		oe.alertf("EXIT for %s still not done after %d retries — position OPEN, trying on every %s until the market closes; check Angel One", posKey, n-1, exitRetrySlow)
	}
	log.Printf("%s 🔁 exit retry %d for %s in %s", oe.logPrefix(), n, posKey, delay)
	go func() {
		select {
		case <-time.After(delay):
		case <-oe.stopCh:
			log.Printf("%s 🔁 exit retry %d for %s not sent: shutting down (the next start reconciles it)", oe.logPrefix(), n, posKey)
			return
		}
		closed := oe.marketClosed()
		kl := oe.keyLock(posKey)
		kl.Lock()
		if oe.stopping() {
			kl.Unlock()
			return
		}
		oe.mu.Lock()
		current := oe.exitRetries[posKey] == r
		r.waiting = false
		if current && closed {
			delete(oe.exitRetries, posKey)
		}
		oe.mu.Unlock()
		switch {
		case !current: // that trade is over
			kl.Unlock()
			return
		case closed:
			rec, ok := oe.entry(posKey)
			kl.Unlock()
			if ok && rec.Real {
				oe.alertf("market closed with %s %s still OPEN — its exit was not done; close it next session", posKey, rec.Symbol)
			}
			return
		}
		oe.retryExitLocked(sig, n)
		kl.Unlock()
		oe.notifyState()
	}()
}

// readFlat notes a positions reading of posKey and reports whether it is
// the second flat one in a row: right after a BUY the broker's list can
// still miss the position.
func (oe *OrderExecutor) readFlat(posKey string, flat bool) bool {
	oe.mu.Lock()
	defer oe.mu.Unlock()
	r := oe.exitRetries[posKey]
	if r == nil {
		r = &exitRetry{}
		oe.exitRetries[posKey] = r
	}
	twice := flat && r.flat
	r.flat = flat
	return twice
}

// retryExitLocked resends an exit for a position that is still open. The
// broker's net position is checked first, so a retry never sells more than
// is held and never opens a short. Caller holds the position lock.
func (oe *OrderExecutor) retryExitLocked(sig model.Signal, attempt int) {
	prefix := oe.logPrefix()
	posKey := oe.positionKey(sig)
	rec, ok := oe.entry(posKey)
	if !ok || !rec.Real || rec.Pending || rec.ExitOrderID != "" {
		return // closed, still settling (its deferred exit covers it), or another exit in flight
	}
	if !oe.liveSession() {
		oe.exitAlertf(posKey, "exit retry for %s: no live broker session", posKey)
		oe.scheduleExitRetry(sig)
		return
	}
	if oe.settleEarlierSell(sig, posKey, rec) {
		return
	}
	held, err := oe.brokerNetQty(rec.Symbol, rec.Token)
	if err != nil {
		log.Printf("%s ⚠️  exit retry for %s: broker positions unreadable: %v", prefix, posKey, err)
		oe.scheduleExitRetry(sig)
		return
	}
	ours := held
	if held > 0 {
		ours -= oe.heldByOthers(posKey, rec)
	}
	flatTwice := oe.readFlat(posKey, held == 0)
	switch {
	case held < 0:
		oe.alertf("exit retry for %s: broker shows %s SHORT %d — not selling; check manually", posKey, rec.Symbol, held)
		return
	case held == 0 && !flatTwice:
		log.Printf("%s exit retry for %s: broker shows flat — reading once more before closing", prefix, posKey)
		oe.scheduleExitRetry(sig)
		return
	case held == 0:
		log.Printf("%s ✅ exit retry for %s: broker already flat — closing", prefix, posKey)
		oe.finalizeExit(sig)
		oe.reportFill(sig, "SELL", oe.GetLTP(rec.Token), rec.Quantity, true)
		return
	case ours <= 0:
		oe.exitAlertf(posKey, "exit retry for %s: broker holds %d of %s, all of it other channels' — not selling it; checking again", posKey, held, rec.Symbol)
		oe.scheduleExitRetry(sig)
		return
	}
	qty := min(rec.Quantity, ours)
	exit := sig
	exit.Action = model.ActionExit
	exit.SignalTS = time.Time{}
	exit.Reason = fmt.Sprintf("automatic exit retry %d", attempt)
	key := generateIdempotencyKey(exit)
	log.Printf("%s ▶️  exit retry %d for %s: SELL %d %s", prefix, attempt, posKey, qty, rec.Symbol)
	oe.executeReal(exit, posKey, "SELL", rec.Token, rec.Symbol, oe.GetLTP(rec.Token), qty, key)
}

// forceSell re-prices a SELL that did not fill to a LIMIT deepSellPct under
// the bid: it still fills at the best bids, and a falling price has to
// outrun it. A refused price falls back to the usual marketable one. MARKET,
// which Angel may refuse to algos, is used only when no price is known. It
// returns the price now at the broker; last is the one before (nothing is
// sent when the price is unchanged).
func (oe *OrderExecutor) forceSell(orderID, variety, symbol, token string, qty, last int64) int64 {
	const market = -1
	near := oe.marketablePrice("SELL", token, oe.GetLTP(token))
	if near <= 0 {
		if last == market {
			return last
		}
		if err := oe.modifyOrder(orderID, variety, symbol, token, "MARKET", qty, 0); err != nil {
			log.Printf("%s 🏃 SELL %s: no price known, switch to MARKET refused: %v", oe.logPrefix(), orderID, err)
			return last
		}
		log.Printf("%s 🏃 SELL %s: still open, no price known — switched to MARKET", oe.logPrefix(), orderID)
		return market
	}
	tick := oe.tickPaise()
	base := near + oe.chaseTicks()*tick // the bid (or LTP) near was made from
	deep := max(floorTick(base*(100-deepSellPct)/100, tick), tick)
	if deep = min(deep, near); deep == last {
		return last
	}
	err := oe.modifyOrder(orderID, variety, symbol, token, "LIMIT", qty, deep)
	if err == nil {
		log.Printf("%s 🏃 SELL %s: still open — re-priced to %d", oe.logPrefix(), orderID, deep)
		return deep
	}
	log.Printf("%s 🏃 SELL %s: re-price to %d refused: %v", oe.logPrefix(), orderID, deep, err)
	if near == deep || near == last {
		return last
	}
	if err := oe.modifyOrder(orderID, variety, symbol, token, "LIMIT", qty, near); err != nil {
		log.Printf("%s 🏃 SELL %s: re-price to %d refused: %v", oe.logPrefix(), orderID, near, err)
		return last
	}
	return near
}

// keepSellMoving re-prices an exit still open at the broker every
// sellRepriceEvery until it ends or the market closes. The order is
// modified, never sent twice; its settler books the result.
func (oe *OrderExecutor) keepSellMoving(posKey, orderID, variety, symbol, token string, qty int64) {
	if !oe.chaseMode() {
		return
	}
	every := sellRepriceEvery
	go func() {
		var last int64
		for {
			oe.pushes.wait(orderID, every)
			if _, done := oe.pushes.terminal(orderID); done || oe.stopping() || oe.marketClosed() {
				return
			}
			kl := oe.keyLock(posKey)
			kl.Lock()
			if rec, ok := oe.entry(posKey); !ok || rec.ExitOrderID != orderID || oe.stopping() {
				kl.Unlock()
				return
			}
			last = oe.forceSell(orderID, variety, symbol, token, qty, last)
			kl.Unlock()
		}
	}()
}

// adoptOpenSell wraps match for an exit followed without its placement (its
// reply was lost, or the server restarted): the first time the order shows
// as open, the position takes its id in place of exitID and the order is
// re-priced like any other open exit.
func (oe *OrderExecutor) adoptOpenSell(posKey, exitID, symbol, token string, qty int64, match func(map[string]any) (map[string]any, bool)) func(map[string]any) (map[string]any, bool) {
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
			variety := toStr(row["variety"])
			if variety == "" {
				variety = "NORMAL"
			}
			go func() {
				kl := oe.keyLock(posKey)
				kl.Lock()
				defer kl.Unlock()
				if rec, found := oe.entry(posKey); !found || rec.ExitOrderID != exitID {
					return
				}
				oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = oid })
				oe.keepSellMoving(posKey, oid, variety, symbol, token, qty)
			}()
		})
		return row, ok
	}
}

// noteLostSell remembers the tag of a SELL that never showed in the book.
func (oe *OrderExecutor) noteLostSell(posKey, tag string) {
	oe.mu.Lock()
	defer oe.mu.Unlock()
	r := oe.exitRetries[posKey]
	if r == nil {
		r = &exitRetry{}
		oe.exitRetries[posKey] = r
	}
	r.lost = append(r.lost, tag)
}

func (oe *OrderExecutor) forgetLostSell(posKey, tag string) {
	oe.mu.Lock()
	defer oe.mu.Unlock()
	if r := oe.exitRetries[posKey]; r != nil {
		r.lost = slices.DeleteFunc(r.lost, func(t string) bool { return t == tag })
	}
}

// exitFailedBefore reports whether an exit of posKey already failed, so the
// next one, whoever asks for it, must look for the earlier SELL first.
func (oe *OrderExecutor) exitFailedBefore(posKey string) bool {
	oe.mu.RLock()
	defer oe.mu.RUnlock()
	r := oe.exitRetries[posKey]
	return r != nil && (r.n > 0 || len(r.lost) > 0)
}

// settleEarlierSell looks in the order book for a SELL of posKey that went
// out before and is working or filled after all. It reports true when no
// new SELL may be sent now: that order is booked or followed, or the book
// could not be read and the retry waits. Caller holds the position lock.
func (oe *OrderExecutor) settleEarlierSell(sig model.Signal, posKey string, rec OrderRecord) bool {
	book, err := oe.readOrderBook()
	if err != nil {
		log.Printf("%s ⚠️  exit retry for %s: order book unreadable (%v) — not selling blind", oe.logPrefix(), posKey, err)
		oe.scheduleExitRetry(sig)
		return true
	}
	var row map[string]any
	lostTag := ""
	oe.mu.RLock()
	r := oe.exitRetries[posKey]
	var lost []string
	if r != nil {
		lost = append(lost, r.lost...)
	}
	oe.mu.RUnlock()
	for _, tag := range lost {
		if found, ok := matchByTags(tag, retryTag(tag))(book); ok && (!rowRejected(found) || parseFillRow(found).Partial()) {
			row = found
			lostTag = tag
			break
		}
	}
	if row == nil {
		id := oe.untrackedSell(book, rec)
		if id == "" {
			return false
		}
		row, _ = findOrderByID(book, id)
	}
	id, f := toStr(row["orderid"]), parseFillRow(row)

	// Our resting stop and that SELL must never both fill.
	switch oe.cancelStopForExit(sig, posKey) {
	case stopUnknown:
		oe.scheduleExitRetry(sig)
		return true
	case stopFilled:
		if f.terminal() {
			oe.alertf("%s: its stop and an earlier SELL %s both filled — check Angel for a short %s", posKey, id, rec.Symbol)
			return true
		}
		variety := toStr(row["variety"])
		if variety == "" {
			variety = "NORMAL"
		}
		api := oe.brokerAPI()
		if api == nil {
			oe.alertf("%s closed by its stop, but SELL %s still works and there is no session — cancel it in Angel One", posKey, id)
		} else if res, err := api.CancelOrder(id, variety); err != nil || !statusOK(res) {
			oe.alertf("%s closed by its stop, but SELL %s could not be cancelled (%v %v) — cancel it in Angel One", posKey, id, err, res)
		}
		return true
	}
	oe.forgetLostSell(posKey, lostTag) // booked below or by its follower, once
	if f.terminal() {
		log.Printf("%s ✅ exit retry for %s: earlier SELL %s arrived after all (%s) — not selling again", oe.logPrefix(), posKey, id, f.Status)
		oe.journalFill(toStr(row["ordertag"]), id, f, "retry")
		oe.applyExitResult(sig, id, f)
		return true
	}
	oe.alertf("EXIT %s: an earlier SELL %s is still working — following it, not selling again", posKey, id)
	oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = id })
	oe.pollOrderAsync(posKey, "earlier SELL "+id, id, oe.adoptOpenSell(posKey, id, rec.Symbol, rec.Token, rec.Quantity, matchByID(id)),
		func(_ string, f fillResult) { oe.applyExitResult(sig, id, f) }, nil)
	return true
}
