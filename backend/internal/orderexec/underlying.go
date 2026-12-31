package orderexec

import (
	"fmt"
	"maps"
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

// SetLots sets the lots per new trade by index (NIFTY, SENSEX, …), paper
// and real. Open trades keep their quantity.
func (oe *OrderExecutor) SetLots(lots map[string]int64) {
	m := maps.Clone(lots)
	oe.lots.Store(&m)
}

// lotsFor is the lots per trade of symbol's index.
func (oe *OrderExecutor) lotsFor(symbol string) int64 {
	p, ok := extraProfileOf(symbol)
	if !ok {
		p = underlying.Primary()
	}
	if m := oe.lots.Load(); m != nil && (*m)[p.Key] > 0 {
		return (*m)[p.Key]
	}
	return oe.cfg.LiveLots
}

// contractLot is symbol's lot size in the instrument master. There is no
// fallback number: the exchange changes lot sizes (SENSEX 20 → 25 in January
// 2027), and a guessed size would be refused or book a wrong P&L.
func (oe *OrderExecutor) contractLot(symbol string) (int64, error) {
	lot, err := oe.lotSizeOf(symbol)
	if err != nil {
		return 0, fmt.Errorf("lot size unknown for %s: %w", symbol, err)
	}
	if lot <= 0 {
		return 0, fmt.Errorf("lot size unknown for %s: the instrument master says %d", symbol, lot)
	}
	return lot, nil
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
