package orderexec

import (
	"strings"
	"time"

	"trading-systemv1/internal/model"
)

// markRestored notes the held real positions of a restored snapshot. Their
// first new SELL goes through checkRestoredExit: a SELL sent just before
// the restart is missing from the snapshot when saving it failed.
// The caller holds oe.mu.
func (oe *OrderExecutor) markRestored() {
	oe.restored = make(map[string]bool)
	for k, r := range oe.entryOrders {
		if r.Real && !r.Pending && r.ExitOrderID == "" {
			oe.restored[k] = true
		}
	}
}

func (oe *OrderExecutor) isRestored(posKey string) bool {
	oe.mu.RLock()
	defer oe.mu.RUnlock()
	return oe.restored[posKey]
}

// checkRestoredExit asks the broker, before the first new SELL of a
// position restored after a restart, whether an earlier SELL already closed
// or is closing it. It returns the quantity to sell, 0 when this exit must
// not send a SELL: the earlier one is followed, the position is closed, or
// the broker could not be read and the exit is retried. Modifying the
// resting stop into the exit needs no check: that is one order.
// Caller holds the position lock.
func (oe *OrderExecutor) checkRestoredExit(sig model.Signal, posKey string, qty int64) int64 {
	rec, ok := oe.entry(posKey)
	if !ok || !oe.isRestored(posKey) {
		return qty
	}
	start := time.Now()
	book, err := oe.readOrderBook()
	if err != nil {
		oe.exitAlertf(posKey, "EXIT %s after a restart waits: order book unreadable (%v), and a SELL may have gone out before it — retrying", posKey, err)
		oe.scheduleExitRetry(sig)
		return 0
	}
	if rec.SLOrderID != "" {
		if row, found := findOrderByID(book, rec.SLOrderID); found && parseFillRow(row).Status == "complete" {
			return qty // the stop filled: cancelStopForExit books it
		}
	}
	if id := oe.untrackedSell(book, rec); id != "" {
		oe.alertf("EXIT %s: SELL %s sent before the restart is still working — following it, not selling again", posKey, id)
		oe.updateEntry(posKey, func(r *OrderRecord) { r.ExitOrderID = id })
		oe.clearRestored(posKey)
		oe.pollOrderAsync(posKey, "SELL "+id+" from before the restart", id, matchByID(id), func(_ string, f fillResult) {
			oe.applyExitResult(sig, id, f)
		}, nil)
		return 0
	}
	held, err := oe.brokerNetQty(rec.Symbol, rec.Token)
	if err != nil {
		oe.exitAlertf(posKey, "EXIT %s after a restart waits: positions unreadable (%v) — retrying", posKey, err)
		oe.scheduleExitRetry(sig)
		return 0
	}
	ours := held - oe.heldByOthers(posKey, rec)
	switch {
	case held == 0:
		oe.alertf("EXIT %s: broker already flat after the restart — closed, not sold again", posKey)
		oe.finalizeExit(sig)
		oe.reportFill(sig, "SELL", oe.GetLTP(rec.Token), rec.Quantity, true)
		return 0
	case ours <= 0:
		oe.alertf("EXIT %s: broker holds %d of %s, all of it other strategies' — not sold again; the position check closes it", posKey, held, rec.Symbol)
		return 0
	case ours < qty:
		oe.updateEntry(posKey, func(r *OrderRecord) { r.Quantity = ours })
		qty = ours
	}
	oe.clearRestored(posKey)
	oe.ObserveStage("exit_restart_check", time.Since(start))
	return qty
}

func (oe *OrderExecutor) clearRestored(posKey string) {
	oe.mu.Lock()
	delete(oe.restored, posKey)
	oe.mu.Unlock()
}

// untrackedSell is the id of a SELL of rec's contract still working at the
// broker that no position of ours accounts for, "" if none.
func (oe *OrderExecutor) untrackedSell(book map[string]any, rec OrderRecord) string {
	known := make(map[string]bool)
	oe.mu.RLock()
	for _, r := range oe.entryOrders {
		known[r.SLOrderID] = true
		known[r.ExitOrderID] = true // an id, or "tag:<ordertag>"
	}
	oe.mu.RUnlock()
	ex := oe.bookExchange(rec.Symbol)
	rows, _ := book["data"].([]any)
	for _, v := range rows {
		row, ok := v.(map[string]any)
		if !ok || !strings.EqualFold(toStr(row["transactiontype"]), "SELL") || toStr(row["symboltoken"]) != rec.Token {
			continue
		}
		if e := toStr(row["exchange"]); e != "" && !strings.EqualFold(e, ex) {
			continue
		}
		id := toStr(row["orderid"])
		if id == "" || known[id] || known["tag:"+toStr(row["ordertag"])] || known["tag:"+strings.TrimSuffix(toStr(row["ordertag"]), "R")] {
			continue
		}
		if !parseFillRow(row).terminal() {
			return id
		}
	}
	return ""
}

// heldByOthers is how much of rec's contract our other real positions hold.
func (oe *OrderExecutor) heldByOthers(posKey string, rec OrderRecord) int64 {
	oe.mu.RLock()
	defer oe.mu.RUnlock()
	var n int64
	for k, r := range oe.entryOrders {
		if k != posKey && r.Real && !r.Pending && r.Token == rec.Token && r.Symbol == rec.Symbol {
			n += r.Quantity
		}
	}
	return n
}
