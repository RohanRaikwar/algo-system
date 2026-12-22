package tgsignal

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/llmconf"
	"trading-systemv1/internal/model"
)

func entry(name string, r CallReader, lim llmLimits) llmCompany {
	lim.Company = name
	return llmCompany{ident: name, name: name, model: name, reader: r, lim: lim}
}

func queueWith(list ...llmCompany) *llmScheduler {
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.setProviders(list, nil, 15*time.Minute, true)
	return s
}

// usageReader answers every message with that many tokens used.
type usageReader int

func (u usageReader) Read(context.Context, string, string) (LLMResult, error) {
	return LLMResult{Kind: "noise", Usage: Usage{Total: int(u)}}, nil
}

// Whichever of its four limits is used up, the company is skipped and
// another one reads; also for a trade message.
func TestEachLimitSkipsTheCompany(t *testing.T) {
	cost := estimate("1", "")
	for name, lim := range map[string]llmLimits{
		"requests per minute": {RPM: 1}, "requests per day": {RPD: 1}, "tokens per minute": {TPM: cost + 10}, "tokens per day": {TPD: cost},
	} {
		used := usageReader(cost)
		s := queueWith(entry("limited", used, lim), entry("free", &ctxReader{}, llmLimits{}))
		if got := askedOf(t, s, prioExit, "1", "2", "3"); !slices.Equal(got, []string{"limited", "free", "free"}) {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Tokens per day free up again hour by hour.
func TestDayTokensWait(t *testing.T) {
	var d dayUse
	at := time.Date(2026, 12, 23, 10, 30, 0, 0, time.UTC)
	d.add(600, at)
	d.add(300, at.Add(2*time.Hour))
	now := at.Add(3 * time.Hour)
	if w := d.wait(100, 1000, now); w != 0 {
		t.Fatalf("fits, waits %s", w)
	}
	if w := d.wait(200, 1000, now); w != 20*time.Hour+30*time.Minute { // the 10:00 hour ends its day at 10:00
		t.Fatalf("waits %s", w)
	}
	if w := d.wait(5000, 1000, now); w != 22*time.Hour+30*time.Minute { // more than a day's limit: when all is free
		t.Fatalf("waits %s", w)
	}
}

// Saving does not reset what an unchanged company used, nor its block; a
// changed limit keeps the count.
func TestSetProvidersKeepsCounts(t *testing.T) {
	a, b := &ctxReader{}, &ctxReader{}
	s := queueWith(entry("a", a, llmLimits{RPD: 3}))
	askedOf(t, s, prioExit, "1", "2")
	s.mu.Lock()
	until := s.now().Add(time.Hour)
	s.providers[0].blocked = until
	s.mu.Unlock()
	s.setProviders([]llmCompany{entry("b", b, llmLimits{}), entry("a", a, llmLimits{RPD: 3})}, nil, 0, true)
	p := s.providers[1]
	if left := int(p.dayReqs.level + 0.5); left != 1 || !p.blocked.Equal(until) || p.reads != 2 {
		t.Fatalf("left %d, blocked %v, reads %d", left, p.blocked, p.reads)
	}
	s.setProviders([]llmCompany{entry("a", a, llmLimits{RPD: 10})}, nil, 0, true)
	if p := s.providers[0]; int(p.dayReqs.level+0.5) != 8 || !p.blocked.IsZero() {
		t.Fatalf("left %v of 10 after 2, blocked %v", p.dayReqs.level, p.blocked)
	}
	renamed := entry("a", a, llmLimits{RPD: 10})
	renamed.name = "new name"
	s.setProviders([]llmCompany{renamed}, nil, 0, true)
	if p := s.providers[0]; p.name != "new name" || int(p.dayReqs.level+0.5) != 8 {
		t.Fatalf("%s %v", p.name, p.dayReqs.level)
	}
}

// gateReader answers when the test lets it.
type gateReader struct{ started, open chan struct{} }

func (g *gateReader) Read(context.Context, string, string) (LLMResult, error) {
	g.started <- struct{}{}
	<-g.open
	return LLMResult{Kind: "noise"}, nil
}

// Changed during a read: it ends, the next one goes to the new company.
// Switched off: queued reads fail at once instead of waiting.
func TestSetProvidersWhileReading(t *testing.T) {
	g := &gateReader{started: make(chan struct{}, 1), open: make(chan struct{})}
	s := queueWith(entry("old", g, llmLimits{}))
	type out struct {
		res LLMResult
		err error
	}
	ask := func(text string) chan out {
		ch := make(chan out, 1)
		s.submit(&llmJob{prio: prioExit, text: text, deadline: time.Now().Add(time.Minute), done: func(r LLMResult, err error) { ch <- out{r, err} }})
		return ch
	}
	first := ask("1")
	<-g.started
	second := ask("2")
	s.setProviders([]llmCompany{entry("new", &ctxReader{}, llmLimits{})}, nil, 0, true)
	close(g.open)
	if o := <-first; o.err != nil || o.res.Provider != "old" {
		t.Fatalf("running read %+v", o)
	}
	if o := <-second; o.err != nil || o.res.Provider != "new" {
		t.Fatalf("next read %+v", o)
	}
	s.setProviders(nil, nil, 0, false)
	select {
	case o := <-ask("3"):
		if !errors.Is(o.err, ErrLLMNoQuota) {
			t.Fatalf("%+v", o)
		}
	case <-time.After(time.Second):
		t.Fatal("a read waits although the LLM is off")
	}
}

// A company that refuses its key does not cost the message: the next reads it.
func TestRefusedKeyMovesOn(t *testing.T) {
	refusing := &ctxReader{err: &rateError{wait: refusedFor, refused: "key refused (HTTP 401)", err: errors.New("HTTP 401")}}
	s := queueWith(entry("bad", refusing, llmLimits{}), entry("good", &ctxReader{}, llmLimits{}))
	if got := askedOf(t, s, prioExit, "1", "2"); !slices.Equal(got, []string{"good", "good"}) {
		t.Fatal(got)
	}
	h := s.stats().Health[0]
	if h.Fails != 1 || h.LastError != "key refused (HTTP 401)" || h.LimitedUntil.IsZero() {
		t.Fatalf("%+v", h)
	}
}

type llmFile struct {
	mu     sync.Mutex
	cfg    llmconf.Config
	err    error
	resets int
}

func (m *llmFile) Load(context.Context) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, _ := json.Marshal(m.cfg)
	return b, m.err
}
func (m *llmFile) Save(context.Context, []byte) error { return nil }
func (m *llmFile) Reset()                             { m.mu.Lock(); m.resets++; m.mu.Unlock() }

func testCompanies(store llmconf.Store, check func(*OpenAIReader) error) (*llmCompanies, *handler) {
	h := newHandler(Config{}, nil, nil, func(model.TGSignal) error { return nil }, func(model.TGFollowUp) error { return nil })
	return &llmCompanies{q: h.sched, store: store, saved: func(context.Context) (int64, error) { return 0, nil },
		check: func(_ context.Context, r *OpenAIReader) error { return check(r) },
		ready: map[string]*OpenAIReader{}, down: map[string]string{}, first: make(chan struct{})}, h
}

func co(name string) llmconf.Company {
	return llmconf.Company{ID: name, Name: name, URL: "https://" + name + ".example.com/v1", Model: "m", Key: "secret-" + name}
}

// The switch and the companies apply live; one that is down is shown with
// its reason (never its key), skipped, and picked up once it answers.
func TestCompaniesFollowSettings(t *testing.T) {
	ctx := context.Background()
	bDown := true
	store := &llmFile{err: errors.New("mega down")}
	c, h := testCompanies(store, func(r *OpenAIReader) error {
		if bDown && strings.Contains(r.baseURL, "//b.") {
			return errors.New("key refused (HTTP 401): " + r.apiKey)
		}
		return nil
	})
	if c.load(ctx, 0) || h.llmOn() {
		t.Fatal("on although MEGA is down")
	}
	store.err = nil
	store.cfg = llmconf.Config{Version: 5, On: true, RestMin: 15, Companies: []llmconf.Company{co("b"), co("a")}}
	if c.load(ctx, 6) {
		t.Fatal("an older file than the saved one counted as current")
	}
	st := h.sched.stats()
	if !h.llmOn() || st.Providers != 1 || st.First != "a" || len(st.Health) != 2 || st.Health[1].Name != "b" ||
		!strings.Contains(st.Health[1].Down, "key refused") || strings.Contains(st.Health[1].Down, "secret") {
		t.Fatalf("on=%v %+v", h.llmOn(), st)
	}
	bDown = false
	c.checkAll(ctx)
	if st := h.sched.stats(); st.Providers != 2 || st.First != "b" || st.Health[1].Down != "" {
		t.Fatalf("%+v", st)
	}
	store.cfg.Version, store.cfg.On = 7, false
	if !c.load(ctx, 7) || h.llmOn() {
		t.Fatal("still on after it was switched off")
	}
	store.cfg.Version, store.cfg.On = 8, true
	store.cfg.Companies[0].Off = true
	if !c.load(ctx, 8) || !h.llmOn() || h.sched.stats().First != "a" {
		t.Fatalf("%+v", h.sched.stats())
	}
	store.cfg.Version, store.cfg.Companies = 9, nil
	if !c.load(ctx, 9) || h.llmOn() {
		t.Fatal("on with no company")
	}
}

// The loop reads the file again when a newer version is announced.
func TestCompaniesSeeNewVersion(t *testing.T) {
	store := &llmFile{cfg: llmconf.Config{Version: 1, On: true, Companies: []llmconf.Company{co("a")}}}
	c, h := testCompanies(store, func(*OpenAIReader) error { return nil })
	var mu sync.Mutex
	saved := int64(1)
	c.saved = func(context.Context) (int64, error) { mu.Lock(); defer mu.Unlock(); return saved, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.run(ctx)
	<-c.first
	if st := h.sched.stats(); st.First != "a" {
		t.Fatalf("%+v", st)
	}
	store.mu.Lock()
	store.cfg = llmconf.Config{Version: 2, On: true, Companies: []llmconf.Company{co("z")}}
	store.mu.Unlock()
	mu.Lock()
	saved = 2
	mu.Unlock()
	for end := time.Now().Add(3 * llmVersionEvery); h.sched.stats().First != "z"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the new version was not read")
		}
	}
}

// Without MEGA the LLM stays off and nothing waits for it.
func TestCompaniesWithoutMega(t *testing.T) {
	c, h := testCompanies(nil, nil)
	c.run(context.Background())
	<-c.first
	if known, _, _ := h.sched.state(); !known || h.llmOn() {
		t.Fatal("LLM on without settings")
	}
}
