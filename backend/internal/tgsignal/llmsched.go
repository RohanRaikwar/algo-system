package tgsignal

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/circuitbreaker"
	"trading-systemv1/internal/model"
)

// The LLM scheduler runs every LLM read of the service: one priority
// queue, a token budget per provider, failover to a second provider, and
// one request for identical prompts. Workers never sleep on a 429: the job
// goes back to the queue and the next provider takes it.

// llmPrio orders LLM reads, most urgent first.
type llmPrio int

const (
	prioExit    llmPrio = iota // a word message on a held call
	prioConfirm                // a word message on a waiting call
	prioVerify                 // the LLM check of a call armed on the regex
	prioNew                    // a possible call the regex cannot read
	prioAudit                  // the LLM's reading of a fast exit, log only
	prioNoise                  // other chat
	numPrios
)

var prioNames = [numPrios]string{"exit", "confirm", "verify", "new", "audit", "noise"}

func (p llmPrio) String() string { return prioNames[p] }

// ErrLLMStale is a read that did not start before its deadline.
var ErrLLMStale = errors.New("LLM read not started before its deadline")

// ErrLLMDaySaved is a noise read skipped because every provider has used
// noiseDayPct % of its daily tokens: the rest is kept for trade reads.
var ErrLLMDaySaved = errors.New("LLM read skipped: day budget kept for trade reads")

// ErrLLMNoQuota is a read no provider can take before its deadline: every
// one is out of its limit. It fails at once, as an outage.
var ErrLLMNoQuota = errors.New("every LLM provider is out of quota")

// noiseDayReqPct and auditDayReqPct of a provider's requests per day are
// kept for trade reads: noise and audit reads do not start below them. A
// free key has as few as 100 a day (one freed every 14m24s once they are
// used), and chat alone would use them by noon.
const (
	noiseDayReqPct = 50
	auditDayReqPct = 20
)

// noQuotaEvery is the shortest time between two no-quota reports.
const noQuotaEvery = time.Hour

// noiseDayPct: a noise read (dashboard only) does not use a provider that
// has used this share of its daily token limit (TG_LLM_NOISE_DAY_PCT).
const noiseDayPct = 80

// lowReservePct of each provider's minute budget is left for trade reads:
// low reads (audits, noise) do not start below it.
const lowReservePct = 30

// lowPrio reports a read nothing trades on: it uses at most lowWorkers
// workers and leaves lowReservePct of the minute budget.
func lowPrio(p llmPrio) bool { return p >= prioAudit }

// lowWorkers is how many workers low reads may use at once: two always
// stay free for trade reads.
func (s *llmScheduler) lowWorkers() int { return max(1, s.workers-2) }

// llmJob is one read. done is called once, from a scheduler goroutine; it
// must not block.
type llmJob struct {
	prio     llmPrio
	text     string
	ctxText  string
	deadline time.Time
	done     func(LLMResult, error)
	queuedAt time.Time

	key      uint64
	cost     int
	tries    int
	tried    map[*llmProvider]bool    // providers that read it
	badModel map[string]bool          // models that gave a bad reply to it
	waiters  []func(LLMResult, error) // identical prompts read once
	dropErr  error                    // why next gave it up
}

// Attempts per job across providers, and the reading cache size.
const (
	llmMaxTries  = 3
	llmCacheSize = 512
)

// triedBy notes that p reads j. The caller holds the scheduler's mu.
func (j *llmJob) triedBy(p *llmProvider) {
	if j.tried == nil {
		j.tried = make(map[*llmProvider]bool)
	}
	j.tried[p] = true
}

// prioTimeout is one attempt's timeout by priority: an urgent read that
// hangs moves to the next provider long before the call goes stale.
var prioTimeout = [numPrios]time.Duration{
	prioExit: 4 * time.Second, prioConfirm: 4 * time.Second, prioVerify: 2500 * time.Millisecond,
	prioNew: 8 * time.Second, prioAudit: 20 * time.Second, prioNoise: 20 * time.Second,
}

// Provider health: a provider with more than healthBadPct % bad replies
// over its last healthWindow reads (at least healthMinReads) is skipped
// for healthSickFor while another provider is up.
const (
	healthWindow   = 20
	healthMinReads = 10
	healthBadPct   = 30
	healthSickFor  = 2 * time.Minute
)

// tokenBucket refills perSec up to cap. cap 0 = unlimited.
type tokenBucket struct {
	cap, level, perSec float64
	last               time.Time
}

func newBucket(perMinute int) tokenBucket {
	return tokenBucket{cap: float64(perMinute), level: float64(perMinute), perSec: float64(perMinute) / 60}
}

func (b *tokenBucket) refill(now time.Time) {
	if b.cap == 0 {
		return
	}
	if !b.last.IsZero() {
		b.level = min(b.cap, b.level+now.Sub(b.last).Seconds()*b.perSec)
	}
	b.last = now
}

// wait is how long until n fits, 0 if it fits now. A cost above the cap
// fits once the bucket is full.
func (b *tokenBucket) wait(n float64) time.Duration {
	if b.cap == 0 {
		return 0
	}
	n = min(n, b.cap)
	if b.level >= n {
		return 0
	}
	return time.Duration((n - b.level) / b.perSec * float64(time.Second))
}

// resize changes the limit to perMinute and keeps what is used.
func (b *tokenBucket) resize(perMinute int) {
	if b.cap == 0 || perMinute == 0 {
		*b = newBucket(perMinute)
		return
	}
	b.level = min(b.level+float64(perMinute)-b.cap, float64(perMinute))
	b.cap, b.perSec = float64(perMinute), float64(perMinute)/60
}

func (b *tokenBucket) take(n float64) {
	if b.cap > 0 {
		b.level -= min(n, b.cap)
	}
}

// dayUse counts tokens used over the last 24 hours in hourly slots, like
// the provider's rolling tokens-per-day limit.
type dayUse struct {
	slots [24]int
	hours [24]int64 // the hour (unix/3600) each slot holds
}

func (d *dayUse) add(n int, now time.Time) {
	h := now.Unix() / 3600
	i := h % 24
	if d.hours[i] != h {
		d.hours[i], d.slots[i] = h, 0
	}
	d.slots[i] += n
}

func (d *dayUse) total(now time.Time) int {
	h := now.Unix() / 3600
	n := 0
	for i := range d.slots {
		if h-d.hours[i] < 24 {
			n += d.slots[i]
		}
	}
	return n
}

// wait is how long until n more fit in limit, 0 if they fit now.
func (d *dayUse) wait(n, limit int, now time.Time) time.Duration {
	over := d.total(now) + min(n, limit) - limit
	if over <= 0 {
		return 0
	}
	h := now.Unix() / 3600
	for age := int64(23); age >= 0; age-- { // the oldest hour frees first
		i := (h - age) % 24
		if d.hours[i] != h-age {
			continue
		}
		if over -= d.slots[i]; over <= 0 {
			return time.Unix((h-age+24)*3600, 0).Sub(now)
		}
	}
	return time.Hour
}

// raiseTo lifts the 24-hour total to at least n (the provider's own count,
// from a tokens-per-day 429); the difference goes to the current hour.
func (d *dayUse) raiseTo(n int, now time.Time) {
	if t := d.total(now); n > t {
		d.add(n-t, now)
	}
}

// llmProvider is one API (primary or fallback) with its own budget.
type llmProvider struct {
	ident   string // what its limits count for; "" = never kept over a change
	lim     llmLimits
	name    string
	model   string // "" if the reader does not say
	reader  CallReader
	cb      *circuitbreaker.CircuitBreaker
	tokens  tokenBucket
	reqs    tokenBucket
	blocked time.Time // after a 429: not before this
	// Daily tokens: used in the last 24 h, and the limit (0 = unknown;
	// set on the dashboard, else learnt from a tokens-per-day 429).
	day      dayUse
	dayLimit int
	// dayReqs are the requests per day, once the provider stated its limit
	// (cap 0 = unknown). Groq frees them one by one over the day.
	dayReqs tokenBucket
	lastErr string // kind of the last failure

	// company: its keys rest together after a 429 (limited). okMS is this
	// one's recent time to answer (0 = unknown); limits how many 429s in a
	// row it gave.
	company string
	okMS    int64
	limits  int

	// health: the last healthWindow reads, true = bad reply.
	window    [healthWindow]bool
	wn, wi    int
	sickUntil time.Time
	// Counters for the dashboard (since start).
	reads, fails, bad, hedgeWins int
	msTotal                      int64
}

// record adds one read to p's health; true when it just turned sick.
func (p *llmProvider) record(bad bool, now time.Time) bool {
	p.window[p.wi] = bad
	p.wi = (p.wi + 1) % healthWindow
	p.wn = min(p.wn+1, healthWindow)
	if p.wn < healthMinReads {
		return false
	}
	n := 0
	for i := range p.wn {
		if p.window[i] {
			n++
		}
	}
	if n*100 <= healthBadPct*p.wn {
		return false
	}
	p.sickUntil = now.Add(healthSickFor)
	p.window, p.wn, p.wi = [healthWindow]bool{}, 0, 0
	return true
}

// setDayReqs takes the provider's own count of its requests per day.
func (p *llmProvider) setDayReqs(limit, left int, now time.Time) {
	p.dayReqs = tokenBucket{cap: float64(limit), level: float64(left), perSec: float64(limit) / (24 * 60 * 60), last: now}
}

// slowMS: a company that needs longer than this on average takes a trade
// read only when no faster one has room.
const slowMS = 1500

// noteMS takes ms into p's recent time to answer.
func (p *llmProvider) noteMS(ms int64) {
	if p.okMS == 0 {
		p.okMS = ms
		return
	}
	p.okMS = (3*p.okMS + ms) / 4
}

// limitBackoff is how long a provider that gave n 429s in a row is left
// alone when it does not say itself: 1 min from the third, doubling to 15.
func limitBackoff(n int) time.Duration {
	if n < 3 {
		return 0
	}
	return min(time.Minute<<min(n-3, 4), 15*time.Minute)
}

func (p *llmProvider) sick(now time.Time) bool { return now.Before(p.sickUntil) }

// dayTokensWait is how long until the tokens per day set on the dashboard
// are no longer used up. A limit only learnt from a 429 gates chat alone (dayFull): the
// company itself says when it is over.
func (p *llmProvider) dayTokensWait(now time.Time) time.Duration {
	if p.lim.TPD <= 0 {
		return 0
	}
	return p.day.wait(1, p.lim.TPD, now)
}

// dayFull reports a provider that has used pct % of its known daily limit.
func (p *llmProvider) dayFull(pct int, now time.Time) bool {
	return p.dayLimit > 0 && p.day.total(now)*100 >= pct*p.dayLimit
}

// llmScheduler is the shared LLM queue.
type llmScheduler struct {
	mu        sync.Mutex
	queues    [numPrios][]*llmJob
	queued    map[uint64]*llmJob // queued or running, by prompt
	cache     map[uint64]*list.Element
	lru       *list.List
	providers []*llmProvider
	workers   int
	running   int
	// lowRunning is how many workers run a low read (lowPrio) now.
	lowRunning int
	wake       chan struct{}
	lastUsed   string
	cacheTTL   time.Duration // 0 = no cache
	now        func() time.Time
	// cost estimates a request before it is sent (estimate by default).
	cost func(text, ctxText string) int
	// on: the LLM is switched on with a company set up (it may still be
	// unreachable). known: the settings were read. down are the companies
	// that could not be reached. All three from setProviders.
	on, known bool
	down      []model.TGLLMProviderStatus
	// hedgeAfter: an exit, confirm or verify read still unanswered after
	// this is also sent to a second provider; the first valid reply wins.
	// 0 = off.
	hedgeAfter time.Duration
	// noisePct: noise reads skip a provider past this share of its daily
	// tokens (noiseDayPct; 0 = no gate).
	noisePct int
	// onNoQuota (optional) is told, at most every noQuotaEvery, that no
	// provider can take a trade read for wait.
	onNoQuota func(wait time.Duration)
	noQuotaAt time.Time
	// rest is how long a company is left alone after a 429 that does not
	// say how long to wait (limited).
	rest time.Duration
}

type cacheEntry struct {
	key uint64
	res LLMResult
	at  time.Time
}

// llmLimits size the scheduler. Zero TPM/RPM = no budget, zero CacheTTL
// = no cache.
type llmLimits struct {
	TPM, RPM int
	Workers  int
	CacheTTL time.Duration
	// HedgeAfter: see llmScheduler.hedgeAfter.
	HedgeAfter time.Duration
	// TPD is the provider's tokens-per-day limit, 0 = unknown (learnt
	// from its first tokens-per-day 429).
	TPD int
	// RPD is its requests-per-day limit, 0 = unknown (learnt from Groq's
	// headers or a requests-per-day 429).
	RPD int
	// Company groups the keys of one company: a 429 on one rests them all.
	// "" = the provider's name.
	Company string
	// Account tells the keys of one company apart (a hash, never the key).
	// Models of one account have their own limits and rest one by one.
	Account string
}

func newLLMScheduler(lim llmLimits) *llmScheduler {
	if lim.Workers <= 0 {
		lim.Workers = 4
	}
	return &llmScheduler{
		queued: make(map[uint64]*llmJob), cache: make(map[uint64]*list.Element), lru: list.New(),
		workers: lim.Workers, cacheTTL: lim.CacheTTL, wake: make(chan struct{}, 1), now: time.Now, cost: estimate,
		hedgeAfter: lim.HedgeAfter, noisePct: noiseDayPct,
	}
}

// addProvider adds an API. The first one added is tried first.
func (s *llmScheduler) addProvider(name string, r CallReader, lim llmLimits) {
	s.mu.Lock()
	defer s.mu.Unlock()
	model := ""
	if m, ok := r.(interface{ ModelName() string }); ok {
		model = m.ModelName()
	}
	if lim.Company == "" {
		lim.Company = name
	}
	s.on, s.known = true, true
	s.providers = append(s.providers, s.newProvider(name, model, r, lim))
}

func (s *llmScheduler) newProvider(name, model string, r CallReader, lim llmLimits) *llmProvider {
	p := &llmProvider{
		lim: lim, name: name, company: lim.Company, model: model, reader: r, cb: circuitbreaker.NewCircuitBreaker(3, 30*time.Second),
		tokens: newBucket(lim.TPM), reqs: newBucket(lim.RPM), dayLimit: lim.TPD,
	}
	if lim.RPD > 0 {
		p.setDayReqs(lim.RPD, lim.RPD, s.now())
	}
	return p
}

// llmCompany is one provider the settings ask for.
type llmCompany struct {
	ident  string // same ident = same account and model: its counts stay
	name   string
	reader CallReader
	model  string
	lim    llmLimits
}

// setProviders replaces the providers while reads run. A provider that
// stays keeps its used-up counts, blocks and health; a removed one ends the
// read it has and gets no more.
func (s *llmScheduler) setProviders(list []llmCompany, down []model.TGLLMProviderStatus, rest time.Duration, on bool) {
	s.mu.Lock()
	now := s.now()
	old := make(map[string]*llmProvider, len(s.providers))
	for _, p := range s.providers {
		if p.ident != "" {
			old[p.ident] = p
		}
	}
	next := make([]*llmProvider, 0, len(list))
	for _, c := range list {
		p := old[c.ident]
		switch {
		case p == nil:
			p = s.newProvider(c.name, c.model, c.reader, c.lim)
			p.ident = c.ident
		default:
			if p.name != c.name { // a running read still logs the old name
				q := *p
				q.name, p = c.name, &q
			}
			p.relimit(c.lim, now)
		}
		next = append(next, p)
	}
	s.providers, s.down, s.rest, s.on, s.known, s.noQuotaAt = next, down, rest, on, true, time.Time{}
	s.mu.Unlock()
	s.poke()
}

// relimit takes limits changed on the dashboard and keeps what is used. A
// 429's block ends: the next read shows whether it still holds.
func (p *llmProvider) relimit(lim llmLimits, now time.Time) {
	old := p.lim
	if lim == old {
		return
	}
	p.lim = lim
	if lim.TPM != old.TPM {
		p.tokens.resize(lim.TPM)
	}
	if lim.RPM != old.RPM {
		p.reqs.resize(lim.RPM)
	}
	if lim.TPD != old.TPD {
		p.dayLimit = lim.TPD
	}
	if lim.RPD != old.RPD {
		p.dayReqs.refill(now)
		usedReqs := int(math.Round(p.dayReqs.cap - p.dayReqs.level))
		p.dayReqs = tokenBucket{} // unknown again
		if lim.RPD > 0 {
			p.setDayReqs(lim.RPD, max(lim.RPD-usedReqs, 0), now)
		}
	}
	p.blocked, p.limits = time.Time{}, 0
}

// state says whether the settings were read, whether the LLM is on, and how
// many companies can read.
func (s *llmScheduler) state() (known, on bool, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.known, s.on, len(s.providers)
}

// estimate is a request's token cost before it is sent: about 4 bytes a
// token, plus the reply cap. The real count corrects the budget after.
func estimate(text, ctxText string) int {
	return (len(systemPromptFor(text, ctxText))+len(text)+len(ctxText))/4 + llmMaxTokens
}

func promptKey(text, ctxText string) uint64 {
	f := fnv.New64a()
	f.Write([]byte(text))
	f.Write([]byte{0})
	f.Write([]byte(ctxText))
	return f.Sum64()
}

// submit queues j. An identical prompt already queued or running takes j
// as a waiter; a fresh cached reading answers at once.
func (s *llmScheduler) submit(j *llmJob) {
	j.key, j.cost = promptKey(j.text, j.ctxText), s.cost(j.text, j.ctxText)
	now := s.now()
	j.queuedAt = now
	s.mu.Lock()
	if e, ok := s.cache[j.key]; ok {
		ce := e.Value.(*cacheEntry)
		if now.Sub(ce.at) < s.cacheTTL {
			s.lru.MoveToFront(e)
			res := ce.res
			res.Usage, res.QueueMS, res.APIMS, res.Provider = Usage{}, 0, 0, "cache"
			s.mu.Unlock()
			j.done(res, nil)
			return
		}
		s.lru.Remove(e)
		delete(s.cache, j.key)
	}
	if old, ok := s.queued[j.key]; ok {
		old.waiters = append(old.waiters, j.done)
		if j.deadline.After(old.deadline) {
			old.deadline = j.deadline
		}
		if j.prio < old.prio && s.unqueue(old) {
			old.prio = j.prio
			s.queues[old.prio] = append(s.queues[old.prio], old)
		}
		s.mu.Unlock()
		return
	}
	s.queued[j.key] = j
	s.queues[j.prio] = append(s.queues[j.prio], j)
	if s.running < s.workers {
		s.running++
		go s.work()
	}
	s.mu.Unlock()
	s.poke()
}

// unqueue removes a waiting job from its queue; false if it is running.
// The caller holds s.mu.
func (s *llmScheduler) unqueue(j *llmJob) bool {
	q := s.queues[j.prio]
	for i, x := range q {
		if x == j {
			s.queues[j.prio] = append(q[:i:i], q[i+1:]...)
			return true
		}
	}
	return false
}

func (s *llmScheduler) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// work runs jobs until the queues are empty.
func (s *llmScheduler) work() {
	for {
		s.mu.Lock()
		j, p, wait, dropped := s.next(s.now())
		if j == nil && wait == 0 {
			s.running--
			s.mu.Unlock()
			finishDropped(dropped)
			return
		}
		s.mu.Unlock()
		finishDropped(dropped)
		if j == nil {
			t := time.NewTimer(wait)
			select {
			case <-s.wake:
			case <-t.C:
			}
			t.Stop()
			continue
		}
		low := lowPrio(j.prio) // counted by next
		s.run(j, p)
		if low {
			s.mu.Lock()
			s.lowRunning--
			s.mu.Unlock()
		}
	}
}

// next takes the most urgent job a provider can run now. Priority is
// strict: while the head job waits for budget, nothing below it runs.
// It returns the wait when a job is queued but cannot run yet, and the
// jobs it gave up (removed, dropErr set): past their deadline, noise no
// provider may take because every one is past its daily share, and reads no
// provider has quota for before their deadline. The caller holds s.mu.
func (s *llmScheduler) next(now time.Time) (*llmJob, *llmProvider, time.Duration, []*llmJob) {
	var dropped []*llmJob
	drop := func(j *llmJob, err error) {
		delete(s.queued, j.key)
		j.dropErr = err
		dropped = append(dropped, j)
	}
	if len(s.providers) == 0 { // switched off, or none reachable: nothing to wait for
		for p, q := range s.queues {
			for _, j := range q {
				drop(j, ErrLLMNoQuota)
			}
			s.queues[p] = nil
		}
		return nil, nil, 0, dropped
	}
	if q := s.queues[prioNoise]; len(q) > 0 && s.noiseBlocked(now) {
		for _, j := range q {
			drop(j, ErrLLMDaySaved)
		}
		s.queues[prioNoise] = nil
	}
	for p := range s.queues {
		kept := s.queues[p][:0]
		for _, j := range s.queues[p] {
			if now.After(j.deadline) {
				drop(j, ErrLLMStale)
				continue
			}
			kept = append(kept, j)
		}
		s.queues[p] = kept
	}
	for p := 0; p < len(s.queues); {
		if len(s.queues[p]) == 0 {
			p++
			continue
		}
		low := lowPrio(llmPrio(p))
		if low && s.lowRunning >= s.lowWorkers() {
			break // a worker that ends a low read takes the next one
		}
		j := s.queues[p][0]
		wait := time.Duration(-1)
		for _, pr := range s.order(j, now) {
			if !pr.cb.Allow() {
				if wait < 0 || time.Second < wait {
					wait = time.Second
				}
				continue
			}
			pr.tokens.refill(now)
			pr.reqs.refill(now)
			keepTokens, keepReqs := 0.0, 0.0
			if low {
				keepTokens, keepReqs = pr.tokens.cap*lowReservePct/100, pr.reqs.cap*lowReservePct/100
			}
			keepDay := 0.0
			switch {
			case llmPrio(p) == prioNoise && s.noisePct > 0:
				keepDay = pr.dayReqs.cap * noiseDayReqPct / 100
			case llmPrio(p) == prioAudit:
				keepDay = pr.dayReqs.cap * auditDayReqPct / 100
			}
			pr.dayReqs.refill(now)
			w := max(pr.blocked.Sub(now), pr.tokens.wait(float64(j.cost)+keepTokens), pr.reqs.wait(1+keepReqs), pr.dayReqs.wait(1+keepDay), pr.dayTokensWait(now), 0)
			if w == 0 {
				if low {
					s.lowRunning++
				}
				pr.tokens.take(float64(j.cost))
				pr.reqs.take(1)
				pr.dayReqs.take(1)
				j.triedBy(pr)
				s.queues[p] = s.queues[p][1:]
				return j, pr, 0, dropped
			}
			if wait < 0 || w < wait {
				wait = w
			}
		}
		if wait <= 0 {
			wait = time.Second // no provider
		}
		if now.Add(wait).After(j.deadline) {
			// Out of quota for longer than the read is worth: fail now, so
			// the regex read goes out at once and the queue moves on.
			s.queues[p] = s.queues[p][1:]
			if llmPrio(p) == prioNoise {
				drop(j, ErrLLMDaySaved)
				continue
			}
			drop(j, ErrLLMNoQuota)
			if !low && s.onNoQuota != nil && (s.noQuotaAt.IsZero() || now.Sub(s.noQuotaAt) >= noQuotaEvery) {
				s.noQuotaAt = now
				go s.onNoQuota(wait)
			}
			continue
		}
		return nil, nil, max(wait, 5*time.Millisecond), dropped
	}
	return nil, nil, 0, dropped
}

// noiseBlocked reports that every provider is past its daily share for
// noise reads. The caller holds s.mu.
func (s *llmScheduler) noiseBlocked(now time.Time) bool {
	if s.noisePct <= 0 || len(s.providers) == 0 {
		return false
	}
	for _, p := range s.providers {
		if !p.dayFull(s.noisePct, now) {
			return false
		}
	}
	return true
}

// order is the providers j may use, best first: ones that have not read
// it before ones that have, and among those not tried, another model
// before one whose model already gave j a bad reply (three keys of one
// model tend to make the same mistake); healthy before sick. A sick
// provider is left out while a healthy one exists. Within each group the
// order is the dashboard's (inOrder). The caller holds s.mu.
func (s *llmScheduler) order(j *llmJob, now time.Time) []*llmProvider {
	healthy := false
	for _, p := range s.providers {
		if !p.sick(now) {
			healthy = true
			break
		}
	}
	providers := s.inOrder(j)
	out := make([]*llmProvider, 0, len(providers))
	for _, rank := range []int{0, 1, 2} {
		for _, p := range providers {
			if s.rank(j, p) != rank || (healthy && p.sick(now)) {
				continue
			}
			if j.prio == prioNoise && s.noisePct > 0 && p.dayFull(s.noisePct, now) {
				continue // keep its last tokens of the day for trade reads
			}
			out = append(out, p)
		}
	}
	return out
}

// inOrder is the providers as listed on the dashboard, so the first free one
// reads; for a trade read the slow ones after all others. The caller holds
// s.mu.
func (s *llmScheduler) inOrder(j *llmJob) []*llmProvider {
	if lowPrio(j.prio) {
		return s.providers
	}
	out := make([]*llmProvider, 0, len(s.providers))
	for _, slow := range []bool{false, true} {
		for _, p := range s.providers {
			if (p.okMS > slowMS) == slow {
				out = append(out, p)
			}
		}
	}
	return out
}

// rank orders providers for j: 0 untried with a fresh model, 1 untried
// with a model that already failed j, 2 tried.
func (s *llmScheduler) rank(j *llmJob, p *llmProvider) int {
	switch {
	case j.tried[p]:
		return 2
	case p.model != "" && j.badModel[p.model]:
		return 1
	}
	return 0
}

// attempt is one provider's read of a job.
type attempt struct {
	p          *llmProvider
	res        LLMResult
	err        error
	start, end time.Time
	cancelled  bool // lost a hedge: not the provider's fault
}

// try reads j on p. Only an outage (429, 5xx, network, timeout) counts
// against p's circuit breaker; a bad reply counts against its health.
func (s *llmScheduler) try(ctx context.Context, j *llmJob, p *llmProvider) attempt {
	a := attempt{p: p, start: s.now()}
	_ = p.cb.Execute(func() error {
		a.res, a.err = p.reader.Read(ctx, j.text, j.ctxText)
		if a.err != nil && errors.Is(ctx.Err(), context.Canceled) {
			a.cancelled = true
			return nil
		}
		var re *rateError
		if errors.As(a.err, &re) {
			return a.err
		}
		return nil
	})
	a.end = s.now()
	return a
}

// timeoutFor is j's attempt timeout, by priority. The job's deadline
// only bounds when it may start.
func (s *llmScheduler) timeoutFor(j *llmJob) time.Duration {
	return prioTimeout[j.prio]
}

// hedgeProvider takes a second provider for j now (budget taken), nil if
// none can run it at once. The caller does not hold s.mu.
func (s *llmScheduler) hedgeProvider(j *llmJob, first *llmProvider) *llmProvider {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	// Another model first: a key of the slow provider's model tends to be
	// slow, or wrong, the same way. Same model only when no other can.
	for _, otherModel := range []bool{true, false} {
		for _, p := range s.order(j, now) {
			if p == first || p.sick(now) || now.Before(p.blocked) || !p.cb.Allow() {
				continue
			}
			if otherModel && first.model != "" && p.model == first.model {
				continue
			}
			p.tokens.refill(now)
			p.reqs.refill(now)
			p.dayReqs.refill(now)
			if p.tokens.wait(float64(j.cost)) > 0 || p.reqs.wait(1) > 0 || p.dayReqs.wait(1) > 0 || p.dayTokensWait(now) > 0 {
				continue
			}
			p.tokens.take(float64(j.cost))
			p.reqs.take(1)
			p.dayReqs.take(1)
			j.triedBy(p)
			return p
		}
	}
	return nil
}

// hedges reports whether j may be sent to a second provider.
func (s *llmScheduler) hedges(j *llmJob) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hedgeAfter > 0 && j.prio <= prioVerify && len(s.providers) > 1
}

// run sends j to p, and for an urgent read still unanswered after
// hedgeAfter also to a second provider; the first valid reply settles it.
// A 429/5xx or a bad reply sends j back to the queue for another
// provider.
func (s *llmScheduler) run(j *llmJob, p *llmProvider) {
	timeout := s.timeoutFor(j)
	results := make(chan attempt, 2)
	var cancels []context.CancelFunc
	launch := func(pr *llmProvider) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		cancels = append(cancels, cancel)
		go func() { results <- s.try(ctx, j, pr) }()
	}
	first := s.now()
	launch(p)
	pending := 1
	var hedgeC <-chan time.Time
	if s.hedges(j) {
		t := time.NewTimer(s.hedgeAfter)
		defer t.Stop()
		hedgeC = t.C
	}
	var won, failed *attempt
	hedged := false
	for pending > 0 && won == nil {
		select {
		case <-hedgeC:
			hedgeC = nil
			if q := s.hedgeProvider(j, p); q != nil {
				hedged = true
				pending++
				launch(q)
				log.Printf("[tgsignal] ⚡ LLM %s read: %s slow after %s, hedged to %s", j.prio, p.name, s.hedgeAfter, q.name)
			}
		case a := <-results:
			pending--
			s.noteAttempt(a)
			if a.err == nil {
				won = &a
			} else if failed == nil || !a.cancelled {
				failed = &a
			}
		}
	}
	for _, c := range cancels {
		c() // the loser of a hedge stops; its result is dropped
	}
	a := won
	if a == nil {
		a = failed
	}
	res, err := a.res, a.err
	res.QueueMS, res.APIMS, res.Provider = a.start.Sub(j.queuedAt).Milliseconds(), a.end.Sub(a.start).Milliseconds(), a.p.name
	now := s.now()

	s.mu.Lock()
	s.lastUsed = a.p.name
	var re *rateError
	switch {
	case err == nil:
		if hedged {
			a.p.hedgeWins++
			if a.p != p {
				p.noteMS(max(p.okMS, now.Sub(first).Milliseconds())) // it had not answered yet
				log.Printf("[tgsignal] ⚡ hedge won by %s (%dms)", a.p.name, res.APIMS)
			}
		}
		// Correct the estimate with what was used, then trust the
		// provider's own count.
		if res.Usage.Total > 0 {
			a.p.tokens.level += float64(j.cost - res.Usage.Total)
			a.p.tokens.level = min(a.p.tokens.level, a.p.tokens.cap)
		}
		if res.rate.ok && a.p.tokens.cap > 0 {
			a.p.tokens.level = min(a.p.tokens.level, float64(res.rate.remainingTokens))
		}
		s.store(j.key, res, now)
	case errors.As(err, &re), isBadReply(err) && s.untried(j):
		if isBadReply(err) && a.p.model != "" {
			if j.badModel == nil {
				j.badModel = make(map[string]bool)
			}
			j.badModel[a.p.model] = true
		}
		j.tries++
		if j.tries < llmMaxTries*len(s.providers) {
			log.Printf("[tgsignal] LLM %s failed (%v), %s read requeued", a.p.name, err, j.prio)
			s.queues[j.prio] = append([]*llmJob{j}, s.queues[j.prio]...)
			s.mu.Unlock()
			s.poke()
			return
		}
	}
	delete(s.queued, j.key)
	s.mu.Unlock()
	finishAll([]*llmJob{j}, res, err)
}

// untried reports whether a provider has not read j yet. The caller
// holds s.mu.
func (s *llmScheduler) untried(j *llmJob) bool {
	for _, p := range s.providers {
		if !j.tried[p] {
			return true
		}
	}
	return false
}

// noteAttempt books one attempt on its provider: a 429 block, health,
// and the dashboard counters.
func (s *llmScheduler) noteAttempt(a attempt) {
	if a.cancelled {
		return
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	p := a.p
	p.reads++
	p.msTotal += a.end.Sub(a.start).Milliseconds()
	if a.err != nil {
		p.fails++
		p.lastErr = failKind(a.err)
	}
	if a.err == nil || errors.Is(a.err, context.DeadlineExceeded) {
		p.noteMS(a.end.Sub(a.start).Milliseconds())
	}
	if a.err == nil {
		p.limits = 0
		p.day.add(a.res.Usage.Total, now)
	}
	if r := a.res.rate; r.dayReqLimit > 0 {
		p.setDayReqs(r.dayReqLimit, r.dayReqLeft, now)
	}
	var re *rateError
	if errors.As(a.err, &re) {
		if re.dayLimit > 0 {
			// A tokens-per-day 429: Groq's own count and wait. The key is
			// not tried again before it said, so the others take the reads.
			if p.dayLimit == 0 {
				p.dayLimit = re.dayLimit
			}
			p.day.raiseTo(re.dayUsed, now)
		}
		if re.rate.dayReqLimit > 0 {
			p.setDayReqs(re.rate.dayReqLimit, re.rate.dayReqLeft, now)
		}
		if re.limited {
			s.limited(p, re, now)
		} else {
			p.block(now.Add(max(re.wait, re.dayWait)))
		}
	}
	bad := isBadReply(a.err)
	if bad {
		p.bad++
	}
	if p.record(bad, now) {
		log.Printf("[tgsignal] 🚑 LLM %s: over %d%% bad replies, skipped for %s while another provider is up", p.name, healthBadPct, healthSickFor)
	}
}

// otherModelOf reports p and q as two models of one account.
func (p *llmProvider) otherModelOf(q *llmProvider) bool {
	return p.lim.Account != "" && p.lim.Account == q.lim.Account && p.model != q.model
}

// block leaves p alone until t. It never shortens a longer block.
func (p *llmProvider) block(t time.Time) {
	if t.After(p.blocked) {
		p.blocked = t
	}
}

// limited rests p after a 429, with the other keys of its company (a second
// account is no way around a company's limit), but not with other models of
// the same key, which have limits of their own: for as long as the company
// said, else until its token budget is full again, else for the rest time of
// the dashboard. Several 429s in a row rest it longer (limitBackoff): its
// stated wait was not enough. The caller holds s.mu.
func (s *llmScheduler) limited(p *llmProvider, re *rateError, now time.Time) {
	p.limits++
	wait, why := max(re.stated, re.dayWait), "its own wait"
	if wait == 0 && re.rate.ok {
		wait, why = re.rate.reset, "until its tokens are back"
	}
	if wait == 0 {
		wait, why = max(re.wait, s.rest), "no wait stated"
	}
	if b := limitBackoff(p.limits); b > wait {
		wait, why = b, fmt.Sprintf("%d limit errors in a row", p.limits)
	}
	until := now.Add(wait)
	p.block(until)
	for _, q := range s.providers {
		if q.company == p.company && !p.otherModelOf(q) {
			q.block(until)
		}
	}
	log.Printf("[tgsignal] 😴 LLM %s: rate limit, rests %s (%s), the next free company reads", p.name, wait.Round(time.Second), why)
}

// store caches a reading. The caller holds s.mu.
func (s *llmScheduler) store(key uint64, res LLMResult, now time.Time) {
	if s.cacheTTL <= 0 {
		return
	}
	if e, ok := s.cache[key]; ok {
		s.lru.Remove(e)
	}
	s.cache[key] = s.lru.PushFront(&cacheEntry{key: key, res: res, at: now})
	for s.lru.Len() > llmCacheSize {
		e := s.lru.Back()
		s.lru.Remove(e)
		delete(s.cache, e.Value.(*cacheEntry).key)
	}
}

// failKind names a failed attempt for the dashboard: never the reply's text,
// which holds the account's id.
func failKind(err error) string {
	var re *rateError
	switch {
	case errors.As(err, &re) && re.rate.dayReqLimit > 0 && re.dayWait > 0:
		return "requests per day used up"
	case errors.As(err, &re) && re.dayLimit > 0:
		return "tokens per day used up"
	case errors.As(err, &re) && re.refused != "":
		return re.refused
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case isBadReply(err):
		return "bad reply"
	}
	if m := reHTTPStatus.FindString(err.Error()); m != "" {
		return m
	}
	return "network"
}

var reHTTPStatus = regexp.MustCompile(`HTTP \d{3}`)

// finishDropped answers the jobs next gave up.
func finishDropped(jobs []*llmJob) {
	for _, j := range jobs {
		finishAll([]*llmJob{j}, LLMResult{}, j.dropErr)
	}
}

func finishAll(jobs []*llmJob, res LLMResult, err error) {
	for _, j := range jobs {
		j.done(res, err)
		for _, w := range j.waiters {
			r := res
			r.Usage = Usage{} // counted once
			w(r, err)
		}
	}
}

// llmQueueStats is the scheduler's state for the dashboard.
type llmQueueStats struct {
	Queue     map[string]int
	Running   int
	Budget    int // tokens all providers have now, -1 = no budget
	Provider  string
	Providers int
	First     string // the first provider's name
	Models    string // the models in use, without repeats
	Health    []model.TGLLMProviderStatus
}

func (s *llmScheduler) stats() llmQueueStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := llmQueueStats{Queue: map[string]int{}, Running: s.running, Budget: -1, Provider: s.lastUsed, Providers: len(s.providers)}
	for _, p := range s.providers {
		h := model.TGLLMProviderStatus{Name: p.name, Reads: p.reads, Fails: p.fails, Bad: p.bad, HedgeWins: p.hedgeWins, Sick: p.sick(s.now()),
			DayTokens: p.day.total(s.now()), DayLimit: p.dayLimit, LastError: p.lastErr}
		if p.dayReqs.cap > 0 {
			p.dayReqs.refill(s.now())
			h.DayReqLimit, h.DayReqsLeft = int(p.dayReqs.cap), int(max(p.dayReqs.level, 0))
		}
		now := s.now()
		if t := now.Add(max(p.blocked.Sub(now), p.dayReqs.wait(1), p.dayTokensWait(now))); t.After(now) {
			h.LimitedUntil = t
		}
		if p.reads > 0 {
			h.AvgMS = p.msTotal / int64(p.reads)
		}
		st.Health = append(st.Health, h)
	}
	st.Health = append(st.Health, s.down...)
	var models []string
	for i, p := range s.providers {
		if i == 0 {
			st.First = p.name
		}
		if p.model != "" && !slices.Contains(models, p.model) {
			models = append(models, p.model)
		}
	}
	st.Models = strings.Join(models, ", ")
	for p, q := range s.queues {
		if len(q) > 0 {
			st.Queue[prioNames[p]] = len(q)
		}
	}
	now := s.now()
	for _, p := range s.providers {
		if p.tokens.cap == 0 {
			continue
		}
		p.tokens.refill(now)
		st.Budget = max(st.Budget, 0) + int(max(p.tokens.level, 0))
	}
	return st
}
