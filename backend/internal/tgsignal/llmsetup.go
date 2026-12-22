package tgsignal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-redis/redis/v8"

	"trading-systemv1/internal/llmconf"
	"trading-systemv1/internal/model"
)

// The LLM companies the dashboard manages (llmconf, stored in MEGA), kept
// current in a queue. tgsignal's own queue and the llmreader service each
// run one llmCompanies.

// newMainQueue is an LLM queue with no company yet.
func newMainQueue(cfg Config) *llmScheduler {
	s := newLLMScheduler(llmLimits{Workers: cfg.LLMWorkers, CacheTTL: cfg.LLMCacheTTL, HedgeAfter: cfg.LLMHedgeAfter})
	s.noisePct = cfg.LLMNoiseDayPct
	return s
}

const (
	llmVersionEvery = 3 * time.Second  // how often a newer version is looked for
	llmRetryDown    = time.Minute      // how often an unreachable company is tried again
	llmRetryLoad    = 30 * time.Second // the longest wait between two reads of the file
	llmCheckMax     = 15 * time.Second // one company's check
)

// llmCompanies follows the settings file and gives its companies to q.
type llmCompanies struct {
	q     *llmScheduler
	store llmconf.Store // nil = no MEGA login: the LLM stays off
	// saved is the version last saved, 0 = none or unknown.
	saved func(ctx context.Context) (int64, error)
	check func(ctx context.Context, r *OpenAIReader) error

	mu     sync.Mutex
	cfg    llmconf.Config
	loaded bool
	ready  map[string]*OpenAIReader // by identity: checked, may read
	down   map[string]string        // by identity: why it may not
	first  chan struct{}            // closed after the first load
}

func newLLMCompanies(cfg Config, rdb *redis.Client, q *llmScheduler) *llmCompanies {
	return &llmCompanies{
		q: q, store: llmconf.NewStore(cfg.MegaEmail, cfg.MegaPassword, cfg.MegaRootDir),
		saved: func(ctx context.Context) (int64, error) {
			v, err := rdb.Get(ctx, model.TGLLMVersionKey).Int64()
			if err == redis.Nil {
				return 0, nil
			}
			return v, err
		},
		check: func(ctx context.Context, r *OpenAIReader) error { return r.CheckModel(ctx) },
		ready: map[string]*OpenAIReader{}, down: map[string]string{}, first: make(chan struct{}),
	}
}

// run keeps q current until ctx ends.
func (c *llmCompanies) run(ctx context.Context) {
	if old := unusedLLMEnv(os.Environ()); len(old) > 0 {
		log.Printf("[llm] ⚠️ these env settings do nothing any more, the dashboard has them (Telegram → LLM reader → Manage): %s", strings.Join(old, ", "))
	}
	if c.store == nil {
		log.Printf("[llm] ⚠️ LLM off: its companies are kept in MEGA, and MEGA_EMAIL / MEGA_PASSWORD are not set")
		c.q.setProviders(nil, nil, 0, false)
		close(c.first)
		return
	}
	var want int64
	var fails int
	var nextLoad, nextDown time.Time
	for {
		if v, err := c.version(ctx); err == nil && v > want {
			want, nextLoad = v, time.Time{}
		}
		now := time.Now()
		have, loaded := c.have()
		switch {
		case (!loaded || have < want) && !now.Before(nextLoad):
			if c.load(ctx, want) {
				fails, nextDown = 0, time.Now().Add(llmRetryDown)
				break
			}
			fails++
			if fails%3 == 0 {
				c.store.Reset() // a session that does not see the new file
			}
			nextLoad = time.Now().Add(min(time.Duration(fails)*llmVersionEvery, llmRetryLoad))
		case loaded && !now.Before(nextDown):
			c.checkAll(ctx)
			nextDown = time.Now().Add(llmRetryDown)
		}
		if !sleepCtx(ctx, llmVersionEvery) {
			return
		}
	}
}

func (c *llmCompanies) version(ctx context.Context) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return c.saved(ctx)
}

func (c *llmCompanies) have() (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.Version, c.loaded
}

// load reads the file and applies it; false when it could not be read or is
// still older than want.
func (c *llmCompanies) load(ctx context.Context, want int64) bool {
	raw, err := c.store.Load(ctx)
	if err != nil {
		log.Printf("[llm] ⚠️ LLM settings not read from MEGA, trying again: %v", err)
		return false
	}
	cfg, err := llmconf.Parse(raw)
	if err != nil {
		log.Printf("[llm] ⚠️ %v", err)
		return false
	}
	have, loaded := c.have()
	if !loaded || cfg.Version > have {
		c.apply(ctx, cfg)
	}
	return cfg.Version >= want
}

// apply takes new settings: companies already checked read at once, the
// others as soon as they answer.
func (c *llmCompanies) apply(ctx context.Context, cfg llmconf.Config) {
	c.mu.Lock()
	keep := map[string]*OpenAIReader{}
	for _, co := range cfg.Companies {
		if r := c.ready[co.Identity()]; r != nil {
			keep[co.Identity()] = r
		}
	}
	first := !c.loaded
	c.cfg, c.ready, c.down, c.loaded = cfg, keep, map[string]string{}, true
	c.push()
	c.mu.Unlock()
	log.Printf("[llm] 🧠 LLM settings version %d: %s, %d companies", cfg.Version, map[bool]string{true: "on", false: "off"}[cfg.On], len(cfg.Companies))
	c.checkAll(ctx)
	if first {
		close(c.first)
	}
}

// checkAll asks every company that may not read yet whether it serves its
// model, all at once.
func (c *llmCompanies) checkAll(ctx context.Context) {
	c.mu.Lock()
	var todo []llmconf.Company
	for _, co := range c.cfg.Companies {
		if c.cfg.On && !co.Off && c.ready[co.Identity()] == nil {
			todo = append(todo, co)
		}
	}
	c.mu.Unlock()
	var wg sync.WaitGroup
	for _, co := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := NewOpenAIReader(co.URL, co.Key, co.Model, co.Reasoning)
			r.client = llmconf.Client(15 * time.Second)
			cctx, cancel := context.WithTimeout(ctx, llmCheckMax)
			defer cancel()
			err := c.check(cctx, r)
			c.mu.Lock()
			defer c.mu.Unlock()
			if err != nil {
				why := llmconf.Redact(err.Error(), co.Key)
				if c.down[co.Identity()] != why {
					log.Printf("[llm] ⚠️ %s (%s) cannot be used, tried again every minute: %s", co.Name, co.Model, why)
				}
				c.down[co.Identity()] = why
			} else {
				log.Printf("[llm] 🧠 %s reads: %s", co.Name, co.Model)
				delete(c.down, co.Identity())
				c.ready[co.Identity()] = r
			}
			c.push()
		}()
	}
	wg.Wait()
}

// push gives q the companies that may read. The caller holds c.mu.
func (c *llmCompanies) push() {
	var list []llmCompany
	var down []model.TGLLMProviderStatus
	on := false
	for _, co := range c.cfg.Companies {
		if !c.cfg.On || co.Off {
			continue
		}
		on = true
		if r := c.ready[co.Identity()]; r != nil {
			list = append(list, llmCompany{ident: co.Identity(), name: co.Name, model: co.Model, reader: r, lim: limitsOf(co)})
		} else if why := c.down[co.Identity()]; why != "" {
			down = append(down, model.TGLLMProviderStatus{Name: co.Name, Down: clip(why, 160)})
		}
	}
	c.q.setProviders(list, down, time.Duration(c.cfg.RestMin)*time.Minute, on)
}

// accountOf names a key without holding it.
func accountOf(key string) string {
	h := sha256.Sum256([]byte(key))
	return hex.EncodeToString(h[:8])
}

func limitsOf(co llmconf.Company) llmLimits {
	lim := llmLimits{TPM: co.TPM, RPM: co.RPM, TPD: co.TPD, RPD: co.RPD, Company: hostOf(co.URL), Account: accountOf(co.Key)}
	if lim.TPM == 0 {
		lim.TPM = llmconf.DefaultTPM
	}
	if lim.RPM == 0 {
		lim.RPM = llmconf.DefaultRPM
	}
	return lim
}

var (
	errNoMega    = errors.New("the LLM companies are kept in MEGA: set MEGA_EMAIL and MEGA_PASSWORD")
	errNoCompany = errors.New("no LLM company set up: dashboard, Telegram → LLM reader → Manage")
)

// LoadLLMReaders returns a reader for each company switched on
// at the dashboard, by name, for the command-line tools.
func LoadLLMReaders(ctx context.Context, cfg Config) (names []string, readers []*OpenAIReader, err error) {
	store := llmconf.NewStore(cfg.MegaEmail, cfg.MegaPassword, cfg.MegaRootDir)
	if store == nil {
		return nil, nil, errNoMega
	}
	raw, err := store.Load(ctx)
	if err != nil {
		return nil, nil, err
	}
	c, err := llmconf.Parse(raw)
	if err != nil {
		return nil, nil, err
	}
	for _, co := range c.Companies {
		if co.Off {
			continue
		}
		r := NewOpenAIReader(co.URL, co.Key, co.Model, co.Reasoning)
		r.client = llmconf.Client(15 * time.Second)
		names, readers = append(names, co.Name), append(readers, r)
	}
	if len(readers) == 0 {
		return nil, nil, errNoCompany
	}
	return names, readers, nil
}
