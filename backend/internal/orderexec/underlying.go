package orderexec

import (
	"strings"

	"trading-systemv1/internal/underlying"
)

// extraProfileOf returns the non-primary underlying whose options symbol
// belongs to (prefix "SENSEX…"), or ok=false for NIFTY and anything
// unknown. NIFTY keeps every executor default, so its orders are unchanged.
func extraProfileOf(symbol string) (underlying.Profile, bool) {
	all := underlying.All()
	for _, p := range all[1:] {
		if strings.HasPrefix(symbol, p.OptionName) {
			return p, true
		}
	}
	return underlying.Profile{}, false
}

// exchangeFor is the options segment an order for symbol goes to: the
// underlying's (BFO for SENSEX), else the configured FNOExchange.
func (oe *OrderExecutor) exchangeFor(symbol string) string {
	if p, ok := extraProfileOf(symbol); ok {
		return p.FNOExchange
	}
	return oe.cfg.FNOExchange
}

// freezeQtyFor is the exchange freeze quantity for symbol's underlying.
func (oe *OrderExecutor) freezeQtyFor(symbol string) int64 {
	if p, ok := extraProfileOf(symbol); ok && p.FreezeQty > 0 {
		return int64(p.FreezeQty)
	}
	return oe.cfg.FreezeQty
}

// paperQtyFor is the size of a paper trade in symbol. NIFTY uses STRAT_QTY
// as before; another underlying trades LiveLots of its own lot size, so its
// paper P&L is on a quantity the exchange would accept.
func (oe *OrderExecutor) paperQtyFor(symbol string) int64 {
	p, ok := extraProfileOf(symbol)
	if !ok {
		return oe.cfg.Qty
	}
	lot, err := oe.lotSizeOf(symbol)
	if err != nil || lot <= 0 {
		lot = int64(p.LotFallback)
	}
	return oe.cfg.LiveLots * lot
}

// paperLotOf is one lot of symbol for a paper trade sized in lots
// (Signal.Lots / ExitLots): the instrument master's lot, else NIFTY's
// STRAT_QTY or the underlying's fallback lot.
func (oe *OrderExecutor) paperLotOf(symbol string) int64 {
	if lot, err := oe.lotSizeOf(symbol); err == nil && lot > 0 {
		return lot
	}
	if p, ok := extraProfileOf(symbol); ok {
		return int64(p.LotFallback)
	}
	return oe.cfg.Qty
}

// underlyingOfStrategy is the underlying key a strategy trades: its
// profile's when it is an SR strategy of an extra underlying, else the
// primary (NIFTY).
func underlyingOfStrategy(name string) string {
	if p, ok := underlying.ByStrategy(name); ok {
		return p.Key
	}
	return underlying.Primary().Key
}

// isTelegramStrategy reports a Telegram channel strategy (TG_*).
func isTelegramStrategy(name string) bool { return strings.HasPrefix(name, "TG_") }

// crossGuarded reports whether the real opposite-side guard applies
// between two different strategies: SR only. A Telegram channel holds one
// trade at a time, and channels never block each other, on any index.
func crossGuarded(a, b string) bool { return !isTelegramStrategy(a) && !isTelegramStrategy(b) }
