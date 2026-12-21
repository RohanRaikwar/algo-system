package stratengine

import (
	"log"
	"sync"
	"time"

	"trading-systemv1/internal/instruments"
	"trading-systemv1/internal/underlying"
)

// ════════════════════════════════════════════════════════════════════
//  Telegram trading on underlyings beyond NIFTY
//  (INDEX_TOKEN=NSE:99926000,BSE:99919000,NSE:99926009).
//
//  Each extra underlying gets its profile and an offline contract resolver
//  (the instrument master + the day's resolved cache) on its own segment,
//  so a Telegram call that names a SENSEX or BANKNIFTY strike resolves to
//  the right contract. No strategy, no greeks, no picker, no ladder — the
//  call carries the strike and side; the executor routes by the symbol's
//  segment. Built whenever Telegram is enabled, independent of SR.
// ════════════════════════════════════════════════════════════════════

// extraUnderlying is the profile and offline resolver of one extra
// underlying, used by the Telegram path to resolve its calls' contracts.
type extraUnderlying struct {
	prof underlying.Profile

	mu     sync.Mutex // guards picker; never held across a broker call
	picker *instruments.StrikePicker
}

// buildTGExtras creates one entry per extra underlying (every index in
// INDEX_TOKEN after the primary) with an offline strike picker on its
// segment. The strike step comes from the instrument master when loaded.
func (svc *Service) buildTGExtras() []*extraUnderlying {
	svc.extras = nil
	now := time.Now()
	for _, p := range underlying.All()[1:] {
		if step := instruments.GetInstrumentMaster().StrikeStep(p.OptionName, p.FNOExchange, now); step > 0 && step != p.StrikeStep {
			log.Printf("[stratengine] %s strike step %d from instrument master (profile said %d)", p.Key, step, p.StrikeStep)
			p.StrikeStep = step
		}
		svc.extras = append(svc.extras, &extraUnderlying{prof: p, picker: instruments.NewStrikePickerFor(nil, p)})
	}
	return svc.extras
}

// extraFor returns the extra underlying whose profile key is key, or nil.
func (svc *Service) extraFor(key string) *extraUnderlying {
	for _, ex := range svc.extras {
		if ex.prof.Key == key {
			return ex
		}
	}
	return nil
}

// extraByIndex returns the extra underlying whose index is token/exchange,
// or nil (the primary, NIFTY, or an unknown index).
func (svc *Service) extraByIndex(token, exchange string) *extraUnderlying {
	for _, ex := range svc.extras {
		if ex.prof.IndexToken == token && (exchange == "" || exchange == ex.prof.IndexExchange) {
			return ex
		}
	}
	return nil
}

// isExtraIndex reports whether token/exchange is a non-primary underlying's
// index (SENSEX, BANKNIFTY): an entry on it buys only its own resolved
// contract, never the NIFTY ATM pair.
func (svc *Service) isExtraIndex(token, exchange string) bool {
	return svc.extraByIndex(token, exchange) != nil
}

// extraResolver returns ex's offline resolver (its segment's strike
// picker). The caller holds nothing; the picker is built once.
func (svc *Service) extraResolver(ex *extraUnderlying) offlineResolver {
	ex.mu.Lock()
	defer ex.mu.Unlock()
	if ex.picker == nil {
		ex.picker = instruments.NewStrikePickerFor(nil, ex.prof)
	}
	return ex.picker
}

// extraQty is a Telegram trade's signal quantity on an extra underlying:
// lots × its own lot size (SENSEX 20), not STRAT_QTY (NIFTY's). The
// executor sizes the paper trade the same way.
func extraQty(lots int64, p underlying.Profile) int64 {
	if lots <= 0 {
		lots = 1
	}
	return lots * int64(p.LotFallback)
}

// extraOffline resolves strike/opt on expiry (or the nearest listed expiry
// when expiry is zero) from the instrument master, without a broker call.
func (svc *Service) extraOffline(ex *extraUnderlying, now, expiry time.Time, strike int64, opt string) (instruments.StrikeInfo, bool) {
	r := svc.extraResolver(ex)
	if expiry.IsZero() {
		return r.LookupNearest(now, strike, opt)
	}
	return r.LookupOn(expiry, strike, opt)
}
