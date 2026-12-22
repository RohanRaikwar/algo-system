package stratengine

import (
	"slices"
	"sync"
	"time"
)

// pastClose is one one-minute candle's close.
type pastClose struct {
	Min int64 // unix minute the candle starts
	C   int64 // paise
}

// pastKept is how many minutes of closes a contract keeps.
const pastKept = int64(pastWindow / time.Minute)

// pastBook keeps the last minutes' closes of the contracts named by the
// callers' open calls, in memory only: loaded once from Angel, then kept
// current from their live prices. Contracts nobody called are not stored.
type pastBook struct {
	mu sync.RWMutex
	m  map[string]*pastEntry // "NFO:token"
}

type pastEntry struct {
	closes []pastClose   // oldest first, at most pastKept minutes
	loaded int64         // minute of the last good download, 0 = none
	busy   chan struct{} // closed when the running download ends; nil = none
	err    error         // of the last download
}

func pastKey(exchange, token string) string { return exchange + ":" + token }

// trimPast keeps the closes of the pastKept minutes ending at the newest.
func trimPast(c []pastClose) []pastClose {
	if len(c) == 0 {
		return c
	}
	from := c[len(c)-1].Min - pastKept
	i := 0
	for i < len(c) && c[i].Min <= from {
		i++
	}
	// Moved to the front, so the backing array never grows past the window.
	return append(c[:0], c[i:]...)
}

// tick folds a live price into its minute, for followed contracts only.
func (b *pastBook) tick(key string, price int64, at time.Time) {
	if price <= 0 {
		return
	}
	b.mu.RLock()
	_, ok := b.m[key]
	b.mu.RUnlock()
	if !ok {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.m[key]
	if e == nil {
		return
	}
	m := at.Unix() / 60
	switch n := len(e.closes); {
	case n > 0 && e.closes[n-1].Min == m:
		e.closes[n-1].C = price
	case n == 0 || e.closes[n-1].Min < m:
		e.closes = trimPast(append(e.closes, pastClose{m, price}))
	}
}

// ready returns the finished closes when they can be used without a
// download: at least pastBarsMin, current to this or the previous minute, and no hole
// since they were downloaded (a feed outage).
func (b *pastBook) ready(key string, now time.Time) ([]int64, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	e := b.m[key]
	if e == nil || e.loaded == 0 {
		return nil, false
	}
	c, nowMin := e.window(now), now.Unix()/60
	if len(finished(c, now)) < pastBarsMin || c[len(c)-1].Min < nowMin-1 {
		return nil, false
	}
	for i := 1; i < len(c); i++ {
		if c[i].Min > e.loaded && c[i].Min-c[i-1].Min > 2 {
			return nil, false
		}
	}
	return finished(c, now), true
}

// window is e's closes of the last pastKept minutes. The caller holds mu.
func (e *pastEntry) window(now time.Time) []pastClose {
	from := now.Unix()/60 - pastKept
	i := 0
	for i < len(e.closes) && e.closes[i].Min <= from {
		i++
	}
	return e.closes[i:]
}

// finished is the closes of c without the running minute, whose price is
// not a close yet: a dip inside it is no falling candle.
func finished(c []pastClose, now time.Time) []int64 {
	if n := len(c); n > 0 && c[n-1].Min >= now.Unix()/60 {
		c = c[:n-1]
	}
	out := make([]int64, len(c))
	for i, v := range c {
		out[i] = v.C
	}
	return out
}

// load follows key and downloads its closes, or joins the download already
// running. The channel closes when it ended.
func (b *pastBook) load(key string, now time.Time, get func() ([]pastClose, error)) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = make(map[string]*pastEntry)
	}
	e := b.m[key]
	if e == nil {
		e = &pastEntry{}
		b.m[key] = e
	}
	if e.busy != nil {
		return e.busy
	}
	done := make(chan struct{})
	e.busy = done
	go func() {
		c, err := get()
		b.mu.Lock()
		if e.err = err; err == nil {
			e.merge(c)
			e.loaded = now.Unix() / 60
		}
		e.busy = nil
		b.mu.Unlock()
		close(done)
	}()
	return done
}

// merge adds downloaded closes. A minute with a live price keeps it: that
// is newer than the candle Angel was still forming. The caller holds mu.
func (e *pastEntry) merge(got []pastClose) {
	at := make(map[int64]int64, len(got)+len(e.closes))
	for _, v := range append(slices.Clone(got), e.closes...) {
		at[v.Min] = v.C
	}
	all := make([]pastClose, 0, len(at))
	for m, c := range at {
		all = append(all, pastClose{m, c})
	}
	slices.SortFunc(all, func(x, y pastClose) int { return int(x.Min - y.Min) })
	e.closes = trimPast(all)
}

// result is what the last download left, for the reader that waited.
func (b *pastBook) result(key string, now time.Time) ([]int64, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	e := b.m[key]
	if e == nil {
		return nil, errPastDropped
	}
	if e.err != nil {
		return nil, e.err
	}
	return finished(e.window(now), now), nil
}

// drop forgets a contract whose calls ended.
func (b *pastBook) drop(key string) {
	b.mu.Lock()
	delete(b.m, key)
	b.mu.Unlock()
}
