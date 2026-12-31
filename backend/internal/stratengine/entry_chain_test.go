package stratengine

import (
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/instruments"
)

// gatedGreeks blocks LoadOptionChain until gate is closed, like a slow
// OptionGreek call.
type gatedGreeks struct {
	chain   []instruments.OptionContract
	started chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func (g *gatedGreeks) LoadOptionChain(time.Time) ([]instruments.OptionContract, error) {
	g.once.Do(func() { close(g.started) })
	<-g.gate
	return g.chain, nil
}

// An entry must not wait for a chain load in progress: the signal path reads
// the cache only.
func TestEntryChainDoesNotWaitOnLoad(t *testing.T) {
	g := &gatedGreeks{chain: []instruments.OptionContract{contract(24000, "CE", 0.5)},
		started: make(chan struct{}), gate: make(chan struct{})}
	svc := &Service{legResolver: symbolResolver{}}
	svc.greeks = g
	now := time.Now()

	loaded := make(chan struct{})
	go func() {
		defer close(loaded)
		if _, err := svc.optionChain(now); err != nil {
			t.Errorf("load: %v", err)
		}
	}()
	<-g.started

	done := make(chan error, 1)
	go func() { _, err := svc.entryChain(now); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cold cache must refuse the entry")
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("entryChain blocked on a chain load in progress")
	}

	close(g.gate)
	<-loaded
	if chain, err := svc.entryChain(now); err != nil || len(chain) != 1 {
		t.Fatalf("after load: chain=%d err=%v", len(chain), err)
	}
}

// A stale cache is refused even though a chain source exists.
func TestEntryChainMaxAge(t *testing.T) {
	g := &fakeGreeks{chain: []instruments.OptionContract{contract(24000, "CE", 0.5)}}
	svc := deltaSvc(g, 2400000)
	svc.cfg.EntryChainMaxAge = time.Minute
	t0 := time.Now()
	warmChain(t, svc, t0)
	if _, err := svc.entryChain(t0.Add(59 * time.Second)); err != nil {
		t.Fatalf("fresh chain refused: %v", err)
	}
	if _, err := svc.entryChain(t0.Add(61 * time.Second)); err == nil {
		t.Fatal("stale chain accepted")
	}
	waitUntil(t, "background refresh", func() bool { return !svc.chainRefreshing.Load() })
}

// offlineFake is an offlineResolver: Lookup* read what the "broker" side
// (ResolveStrike*) has resolved so far.
type offlineFake struct {
	mu     sync.Mutex
	known  map[int64]bool
	broker int
	lot    int64
}

func (f *offlineFake) info(strike int64, opt string) instruments.StrikeInfo {
	return instruments.StrikeInfo{Token: opt + itoa(strike), Symbol: "NIFTY06OCT26" + itoa(strike) + opt, Strike: strike, LotSize: f.lot}
}

func (f *offlineFake) lookup(strike int64, opt string) (instruments.StrikeInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info(strike, opt), f.known[strike]
}

func (f *offlineFake) LookupOn(_ time.Time, strike int64, opt string) (instruments.StrikeInfo, bool) {
	return f.lookup(strike, opt)
}

func (f *offlineFake) LookupNearest(_ time.Time, strike int64, opt string) (instruments.StrikeInfo, bool) {
	return f.lookup(strike, opt)
}

func (f *offlineFake) ResolveStrike(_ time.Time, strike int64, opt string) (instruments.StrikeInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broker++
	if f.known == nil {
		f.known = map[int64]bool{}
	}
	f.known[strike] = true
	return f.info(strike, opt), nil
}

func (f *offlineFake) brokerCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.broker
}

// A contract missing offline refuses the entry with no broker call on the
// signal path; one background lookup caches it for the next signal.
func TestResolveEntryContractNoBrokerOnSignalPath(t *testing.T) {
	r := &offlineFake{}
	svc := &Service{legResolver: r}
	now := time.Now()

	_, err := svc.resolveEntryContract(now, time.Time{}, 24000, "CE")
	if err == nil {
		t.Fatal("offline miss must refuse")
	}
	waitUntil(t, "background lookup", func() bool { return r.brokerCalls() == 1 && !svc.contractWarming.Load() })

	info, err := svc.resolveEntryContract(now, time.Time{}, 24000, "CE")
	if err != nil || info.Token != "CE24000" {
		t.Fatalf("after warm-up: %+v %v", info, err)
	}
	if r.brokerCalls() != 1 {
		t.Fatalf("broker calls = %d, want 1 (background only)", r.brokerCalls())
	}
}

