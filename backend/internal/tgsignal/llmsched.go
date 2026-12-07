package tgsignal

import (
	"container/list"
	"context"
	"errors"
	"hash/fnv"
	"log"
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

// noiseDayPct: a noise read (dashboard only) does not use a provider that
// has used this share of its daily token limit (TG_LLM_NOISE_DAY_PCT).
const noiseDayPct = 80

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
	tried    uint64                   // providers that read it, by index bit
	badModel map[string]bool          // models that gave a bad reply to it
	waiters  []func(LLMResult, error) // identical prompts read once
}

// Attempts per job across providers, and the reading cache size.
const (
	llmMaxTries  = 3
	llmCacheSize = 512
)

// prioTimeout is one attempt's timeout by priority: an urgent read that
// hangs moves to the next provider long before the call goes stale.
var prioTimeout = [numPrios]time.Duration{
	prioExit: 4 * time.Second, prioConfirm: 4 * time.Second, prioVerify: 6 * time.Second,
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

// raiseTo lifts the 24-hour total to at least n (the provider's own count,
// from a tokens-per-day 429); the difference goes to the current hour.
func (d *dayUse) raiseTo(n int, now time.Time) {
	if t := d.total(now); n > t {
		d.add(n-t, now)
	}
}

// llmProvider is one API (primary or fallback) with its own budget.
type llmProvider struct {
	idx     int
	name    string
	model   string // "" if the reader does not say
	reader  CallReader
	cb      *circuitbreaker.CircuitBreaker
	tokens  tokenBucket
	reqs    tokenBucket
	blocked time.Time // after a 429: not before this
	// Daily tokens: used in the last 24 h, and the limit (0 = unknown;
	// TG_LLM_TPD, else learnt from a tokens-per-day 429).
	day      dayUse
	dayLimit int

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

func (p *llmProvider) sick(now time.Time) bool { return now.Before(p.sickUntil) }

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
	wake      chan struct{}
	lastUsed  string
	cacheTTL  time.Duration // 0 = no cache
	now       func() time.Time
	// cost estimates a request before it is sent (estimate by default).
	cost func(text, ctxText string) int
	// hedgeAfter: an exit, confirm or verify read still unanswered after
	// this is also sent to a second provider; the first valid reply wins.
	// 0 = off.
	hedgeAfter time.Duration
	// noisePct: noise reads skip a provider past this share of its daily
	// tokens (noiseDayPct; 0 = no gate).
	noisePct int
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
	s.providers = append(s.providers, &llmProvider{
		idx: len(s.providers), name: name, model: model, reader: r, cb: circuitbreaker.NewCircuitBreaker(3, 30*time.Second),
		tokens: newBucket(lim.TPM), reqs: newBucket(lim.RPM), dayLimit: lim.TPD,
	})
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
		j, p, wait, stale, saved := s.next(s.now())
		if j == nil && wait == 0 {
			s.running--
			s.mu.Unlock()
			finishAll(stale, LLMResult{}, ErrLLMStale)
			finishAll(saved, LLMResult{}, ErrLLMDaySaved)
			return
		}
		s.mu.Unlock()
		finishAll(stale, LLMResult{}, ErrLLMStale)
		finishAll(saved, LLMResult{}, ErrLLMDaySaved)
		if j == nil {
			t := time.NewTimer(wait)
			select {
			case <-s.wake:
			case <-t.C:
			}
			t.Stop()
			continue
		}
		s.run(j, p)
	}
}

// next takes the most urgent job a provider can run now. Priority is
// strict: while the head job waits for budget, nothing below it runs.
// It returns the wait when a job is queued but cannot run yet, and the
// jobs past their deadline (removed), and the noise jobs no provider may
// take because every one is past its daily share (removed, saved). The
// caller holds s.mu.
func (s *llmScheduler) next(now time.Time) (*llmJob, *llmProvider, time.Duration, []*llmJob, []*llmJob) {
	var stale, saved []*llmJob
	if q := s.queues[prioNoise]; len(q) > 0 && s.noiseBlocked(now) {
		for _, j := range q {
			delete(s.queued, j.key)
		}
		saved = q
		s.queues[prioNoise] = nil
	}
	for p := range s.queues {
		kept := s.queues[p][:0]
		for _, j := range s.queues[p] {
			if now.After(j.deadline) {
				delete(s.queued, j.key)
				stale = append(stale, j)
				continue
			}
			kept = append(kept, j)
		}
		s.queues[p] = kept
	}
	for p := range s.queues {
		if len(s.queues[p]) == 0 {
			continue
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
			w := max(pr.blocked.Sub(now), pr.tokens.wait(float64(j.cost)), pr.reqs.wait(1), 0)
			if w == 0 {
				pr.tokens.take(float64(j.cost))
				pr.reqs.take(1)
				j.tried |= 1 << pr.idx
				s.queues[p] = s.queues[p][1:]
				return j, pr, 0, stale, saved
			}
			if wait < 0 || w < wait {
				wait = w
			}
		}
		if wait <= 0 {
			wait = time.Second // no provider
		}
		return nil, nil, max(wait, 5*time.Millisecond), stale, saved
	}
	return nil, nil, 0, stale, saved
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
// provider is left out while a healthy one exists. The caller holds s.mu.
func (s *llmScheduler) order(j *llmJob, now time.Time) []*llmProvider {
	healthy := false
	for _, p := range s.providers {
		if !p.sick(now) {
			healthy = true
			break
		}
	}
	out := make([]*llmProvider, 0, len(s.providers))
	for _, rank := range []int{0, 1, 2} {
		for _, p := range s.providers {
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

// rank orders providers for j: 0 untried with a fresh model, 1 untried
// with a model that already failed j, 2 tried.
func (s *llmScheduler) rank(j *llmJob, p *llmProvider) int {
	switch {
	case j.tried&(1<<p.idx) != 0:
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
			if p.tokens.wait(float64(j.cost)) > 0 || p.reqs.wait(1) > 0 {
				continue
			}
			p.tokens.take(float64(j.cost))
			p.reqs.take(1)
			j.tried |= 1 << p.idx
			return p
		}
	}
	return nil
}

// hedges reports whether j may be sent to a second provider.
func (s *llmScheduler) hedges(j *llmJob) bool {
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
		if j.tried&(1<<p.idx) == 0 {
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
	}
	if a.err == nil {
		p.day.add(a.res.Usage.Total, now)
	}
	var re *rateError
	if errors.As(a.err, &re) {
		p.blocked = now.Add(re.wait)
		if re.rate.ok && re.rate.reset > re.wait {
			p.blocked = now.Add(re.rate.reset)
		}
		if re.dayLimit > 0 {
			// A tokens-per-day 429: Groq's own count and wait. The key is
			// not tried again before it said, so the others take the reads.
			if p.dayLimit == 0 {
				p.dayLimit = re.dayLimit
			}
			p.day.raiseTo(re.dayUsed, now)
			if t := now.Add(re.dayWait); t.After(p.blocked) {
				p.blocked = t
			}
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
	Health    []model.TGLLMProviderStatus
}

func (s *llmScheduler) stats() llmQueueStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := llmQueueStats{Queue: map[string]int{}, Running: s.running, Budget: -1, Provider: s.lastUsed, Providers: len(s.providers)}
	for _, p := range s.providers {
		h := model.TGLLMProviderStatus{Name: p.name, Reads: p.reads, Fails: p.fails, Bad: p.bad, HedgeWins: p.hedgeWins, Sick: p.sick(s.now()),
			DayTokens: p.day.total(s.now()), DayLimit: p.dayLimit}
		if p.reads > 0 {
			h.AvgMS = p.msTotal / int64(p.reads)
		}
		st.Health = append(st.Health, h)
	}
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
