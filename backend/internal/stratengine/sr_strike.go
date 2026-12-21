package stratengine

import (
	"fmt"
	"log"
	"time"

	"trading-systemv1/internal/instruments"
)

// ════════════════════════════════════════════════════════════════════
//  Contract resolution for the signal path — offline first, no SearchScrip.
//
//  A strategy signal names a strike and side; these helpers turn it into
//  the exact listed contract (token + symbol) from the instrument master
//  and the day's resolved cache. The Telegram path uses resolveEntryContract
//  for NIFTY calls and the per-underlying resolver (tg_underlyings.go) for
//  the others.
// ════════════════════════════════════════════════════════════════════

// expiryResolver resolves a contract on a given expiry (the strike picker).
type expiryResolver interface {
	ResolveStrikeOn(expiry time.Time, strike int64, optionType string) (instruments.StrikeInfo, error)
}

// resolveOn resolves strike/opt on expiry; without an expiry (or a resolver
// that cannot pick one) it falls back to the nearest expiry.
func (svc *Service) resolveOn(now, expiry time.Time, strike int64, opt string) (instruments.StrikeInfo, error) {
	r := svc.resolverForLegs()
	if er, ok := r.(expiryResolver); ok && !expiry.IsZero() {
		return er.ResolveStrikeOn(expiry, strike, opt)
	}
	return r.ResolveStrike(now, strike, opt)
}

// offlineResolver resolves contracts without a broker call. Satisfied by
// *instruments.StrikePicker (instrument master + the day's resolved cache).
type offlineResolver interface {
	LookupOn(expiry time.Time, strike int64, optionType string) (instruments.StrikeInfo, bool)
	LookupNearest(now time.Time, strike int64, optionType string) (instruments.StrikeInfo, bool)
}

// lookupOffline is resolveOn without a broker call. ok is false on a miss.
// A resolver that is not an offlineResolver (test fakes, in memory) is
// asked through resolveOn.
func (svc *Service) lookupOffline(now, expiry time.Time, strike int64, opt string) (instruments.StrikeInfo, bool) {
	r := svc.resolverForLegs()
	or, isOffline := r.(offlineResolver)
	if !isOffline {
		info, err := svc.resolveOn(now, expiry, strike, opt)
		return info, err == nil
	}
	if _, isExp := r.(expiryResolver); expiry.IsZero() || !isExp {
		return or.LookupNearest(now, strike, opt)
	}
	return or.LookupOn(expiry, strike, opt)
}

// resolveEntryContract is resolveOn for the signal path: never SearchScrip.
// On a miss the entry is refused and one background broker lookup caches
// the contract for the next signal.
func (svc *Service) resolveEntryContract(now, expiry time.Time, strike int64, opt string) (instruments.StrikeInfo, error) {
	if info, ok := svc.lookupOffline(now, expiry, strike, opt); ok {
		return info, nil
	}
	if svc.contractWarming.CompareAndSwap(false, true) {
		go func() {
			defer svc.contractWarming.Store(false)
			if _, err := svc.resolveOn(time.Now(), expiry, strike, opt); err != nil {
				log.Printf("[stratengine] background lookup %d%s: %v", strike, opt, err)
			}
		}()
	}
	return instruments.StrikeInfo{}, fmt.Errorf("%d%s not in instrument master (broker lookup started)", strike, opt)
}
