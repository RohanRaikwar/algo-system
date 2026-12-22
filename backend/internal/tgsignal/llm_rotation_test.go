package tgsignal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// companies is a queue with one key per name; a name used twice is two keys
// of one company.
func companies(names ...string) (*llmScheduler, []*ctxReader) {
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.rest = 15 * time.Minute
	var rs []*ctxReader
	for i, n := range names {
		r := &ctxReader{}
		rs = append(rs, r)
		s.addProvider(n+string(rune('1'+i)), r, llmLimits{Company: n})
	}
	return s, rs
}

func askedOf(t *testing.T, s *llmScheduler, prio llmPrio, texts ...string) []string {
	t.Helper()
	var got []string
	for _, text := range texts {
		out := readOnce(t, s, prio, text)
		if out.err != nil {
			t.Fatalf("%s: %v", text, out.err)
		}
		got = append(got, out.res.Provider)
	}
	return got
}

// limitErr is a 429; stated 0 = it does not say how long to wait.
func limitErr(stated time.Duration) error {
	return &rateError{wait: 3 * time.Second, limited: true, stated: stated, err: errors.New("HTTP 429")}
}

// A good read rests nobody: the first company keeps reading.
func TestFirstCompanyKeepsReading(t *testing.T) {
	for _, prio := range []llmPrio{prioNoise, prioExit} {
		s, _ := companies("a", "b", "c", "d", "e")
		if got := askedOf(t, s, prio, "1", "2", "3", "4", "5"); !slices.Equal(got, []string{"a1", "a1", "a1", "a1", "a1"}) {
			t.Fatalf("%s: %v", prio, got)
		}
		for _, h := range s.stats().Health {
			if !h.LimitedUntil.IsZero() {
				t.Fatalf("%s rests: %+v", prio, h)
			}
		}
	}
}

// A limit error rests the company: the same message and the next ones go to
// the next free one, without asking the resting one again. After its rest
// the first reads again.
func TestLimitErrorMovesOnAndComesBack(t *testing.T) {
	s, rs := companies("a", "b", "c")
	rs[0].err, rs[1].err = limitErr(time.Minute), limitErr(10*time.Minute)
	if got := askedOf(t, s, prioNoise, "1", "2", "3"); !slices.Equal(got, []string{"c3", "c3", "c3"}) {
		t.Fatalf("%v", got)
	}
	if a, b := rs[0].calls.Load(), rs[1].calls.Load(); a != 1 || b != 1 {
		t.Fatalf("resting companies asked %d and %d times", a, b)
	}
	st := s.stats()
	if d := time.Until(st.Health[0].LimitedUntil); d < 50*time.Second || d > time.Minute || !st.Health[2].LimitedUntil.IsZero() {
		t.Fatalf("a rests %s, %+v", d, st.Health)
	}
	rs[0].err = nil
	s.mu.Lock()
	for _, p := range s.providers { // 61 s later
		p.blocked = p.blocked.Add(-61 * time.Second)
	}
	s.mu.Unlock()
	if got := askedOf(t, s, prioNoise, "4", "5"); !slices.Equal(got, []string{"a1", "a1"}) {
		t.Fatalf("after the rest: %v", got)
	}
}

// How long a company rests after a limit error.
func TestRestAfterLimitError(t *testing.T) {
	for name, c := range map[string]struct {
		err  rateError
		rest time.Duration
		want time.Duration
	}{
		"its own wait":             {rateError{stated: 40 * time.Second}, 15 * time.Minute, 40 * time.Second},
		"daily wait":               {rateError{dayWait: 14 * time.Minute, stated: time.Minute}, 0, 14 * time.Minute},
		"its token reset":          {rateError{rate: rateInfo{ok: true, reset: 7 * time.Second}}, 15 * time.Minute, 7 * time.Second},
		"stated wins over reset":   {rateError{stated: 5 * time.Second, rate: rateInfo{ok: true, reset: time.Minute}}, 15 * time.Minute, 5 * time.Second},
		"none: the dashboard's":    {rateError{}, 15 * time.Minute, 15 * time.Minute},
		"none, dashboard set to 0": {rateError{}, 0, 3 * time.Second},
	} {
		s, _ := companies("a")
		now := time.Now()
		s.now, s.rest = func() time.Time { return now }, c.rest
		c.err.limited, c.err.wait, c.err.err = true, 3*time.Second, errors.New("HTTP 429")
		s.noteAttempt(attempt{p: s.providers[0], err: &c.err})
		if got := s.providers[0].blocked.Sub(now); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
		// A shorter wait, or an outage, does not end the rest early.
		s.noteAttempt(attempt{p: s.providers[0], err: &rateError{wait: time.Second, err: errors.New("HTTP 500")}})
		if got := s.providers[0].blocked.Sub(now); got != c.want {
			t.Errorf("%s: cut to %s", name, got)
		}
	}
}

// The wait a 429 states, in every form the companies use.
func TestStatedWait(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		header, body string
		want         time.Duration
	}{
		{"60", "", time.Minute},
		{"0", "", time.Second},
		{"999999", "", 24 * time.Hour},
		{"Wed, 23 Dec 2026 10:05:00 GMT", "", 5 * time.Minute},
		{"", rpd429, 14*time.Minute + 24*time.Second},
		{"", `{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay": "34s"}]}}`, 34 * time.Second},
		{"", "Please retry in 34.5s.", 34500 * time.Millisecond},
		{"", "Rate limited. Try again in 20 seconds.", 20 * time.Second},
		{"", "try again in 300ms", time.Second},
		{"", "Rate limit exceeded", 0},
		{"soon", "try again later", 0},
	} {
		if got := statedWait(c.header, c.body, now); got != c.want {
			t.Errorf("%q %q: %s, want %s", c.header, c.body, got, c.want)
		}
	}
}

// A long wait at the end of a long error body is read, and the logged error
// stays short.
func TestPostReadsLongWait(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprintf(w, `{"error":{"message":%q,"details":[{"retryDelay":"47s"}]}}`, strings.Repeat("quota ", 300))
	}))
	defer srv.Close()
	_, err := NewOpenAIReader(srv.URL, "k", "m", "").Read(context.Background(), "hi", "")
	var re *rateError
	if !errors.As(err, &re) || !re.limited || re.stated != 47*time.Second || len(err.Error()) > 700 {
		t.Fatalf("%+v, %d bytes", re, len(err.Error()))
	}
}

// A 429 rests only its key: the next key, of the same company or not, reads.
func TestLimitErrorMovesToNextKeyOfSameCompany(t *testing.T) {
	s, rs := companies("a", "a", "b")
	rs[0].err = limitErr(time.Minute)
	if got := askedOf(t, s, prioExit, "1", "2"); !slices.Equal(got, []string{"a2", "a2"}) || rs[2].calls.Load() != 0 {
		t.Fatalf("%v, third key asked %d times", got, rs[2].calls.Load())
	}
}

// A limited key rests alone; every other key keeps reading.
func TestModelsOfOneKeyRestOneByOne(t *testing.T) {
	x, y, z := &ctxReader{err: limitErr(10 * time.Minute)}, &ctxReader{}, &ctxReader{}
	add := func(model, account string, r CallReader) llmCompany {
		return llmCompany{ident: model + account, name: model + account, model: model, reader: r, lim: llmLimits{Company: "groq", Account: account}}
	}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.setProviders([]llmCompany{add("x", "1", x), add("x", "2", z), add("y", "1", y)}, nil, 15*time.Minute, true)
	if got := askedOf(t, s, prioExit, "1", "2"); !slices.Equal(got, []string{"x2", "x2"}) || y.calls.Load() != 0 {
		t.Fatalf("%v, other model asked %d times", got, y.calls.Load())
	}
	z.err, y.err = limitErr(10*time.Minute), limitErr(10*time.Minute) // longer than the read may wait
	readOnce(t, s, prioExit, "2b")
	if out := readOnce(t, s, prioExit, "3"); !errors.Is(out.err, ErrLLMNoQuota) {
		t.Fatalf("both models limited: %+v", out)
	}
}

// Every company resting: the read fails at once, so the built-in rules
// decide now.
func TestAllRestingFailsAtOnce(t *testing.T) {
	s, rs := companies("a", "b")
	rs[0].err, rs[1].err = limitErr(0), limitErr(0)
	start := time.Now()
	if out := readOnce(t, s, prioExit, "1"); !errors.Is(out.err, ErrLLMNoQuota) || time.Since(start) > time.Second {
		t.Fatalf("%+v after %s", out, time.Since(start))
	}
}

// A slow company takes chat, and a trade read only when no fast one is free.
func TestSlowCompanyNotForTrades(t *testing.T) {
	s, _ := companies("slow", "fast")
	s.providers[0].okMS = 2900
	if got := askedOf(t, s, prioVerify, "1", "2"); !slices.Equal(got, []string{"fast2", "fast2"}) {
		t.Fatalf("checks: %v", got)
	}
	if got := askedOf(t, s, prioNoise, "3"); got[0] != "slow1" {
		t.Fatalf("chat: %v", got)
	}
	s.mu.Lock()
	s.providers[1].blocked = time.Now().Add(time.Hour)
	s.providers[0].okMS = 2900 // the fast fake answered the chat
	s.mu.Unlock()
	if got := askedOf(t, s, prioVerify, "4"); got[0] != "slow1" {
		t.Fatalf("fast one resting: %v", got)
	}
}

// A company at its saved requests per day is skipped before it gives an
// error, and shown as resting.
func TestUsedUpCompanyIsSkipped(t *testing.T) {
	s := newLLMScheduler(llmLimits{Workers: 1})
	a := &ctxReader{}
	s.addProvider("a", a, llmLimits{RPD: 1})
	s.addProvider("b", &ctxReader{}, llmLimits{})
	if got := askedOf(t, s, prioExit, "1", "2", "3"); !slices.Equal(got, []string{"a", "b", "b"}) || a.calls.Load() != 1 {
		t.Fatalf("%v", got)
	}
	if h := s.stats().Health; h[0].LimitedUntil.IsZero() || !h[1].LimitedUntil.IsZero() {
		t.Fatalf("%+v", h)
	}
}

// A company that loses a hedge is slow although its answer never came.
func TestHedgeLoserCountsAsSlow(t *testing.T) {
	s := newLLMScheduler(llmLimits{Workers: 1, HedgeAfter: 1600 * time.Millisecond})
	s.addProvider("hangs", hangReader{}, llmLimits{Company: "hangs"})
	s.addProvider("ok", &ctxReader{}, llmLimits{Company: "ok"})
	askedOf(t, s, prioExit, "1")
	if ms := s.providers[0].okMS; ms < 1600 {
		t.Fatalf("latency %d ms", ms)
	}
	start := time.Now()
	if got := askedOf(t, s, prioExit, "2"); got[0] != "ok" || time.Since(start) > time.Second {
		t.Fatalf("%v after %s", got, time.Since(start))
	}
}

type hangReader struct{}

func (hangReader) Read(ctx context.Context, _, _ string) (LLMResult, error) {
	<-ctx.Done()
	return LLMResult{}, ctx.Err()
}

// A company that keeps giving limit errors although its wait was kept rests
// longer each time, up to 15 minutes; a good read resets that.
func TestRepeatedLimitErrorsRestLonger(t *testing.T) {
	s, _ := companies("a")
	p := s.providers[0]
	now := time.Now()
	s.now = func() time.Time { return now }
	var got []time.Duration
	for range 8 {
		s.noteAttempt(attempt{p: p, err: limitErr(5 * time.Second)})
		got = append(got, p.blocked.Sub(now))
		now = p.blocked
	}
	m := time.Minute
	if want := []time.Duration{5 * time.Second, 5 * time.Second, m, 2 * m, 4 * m, 8 * m, 15 * m, 15 * m}; !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	s.noteAttempt(attempt{p: p})
	s.noteAttempt(attempt{p: p, err: limitErr(5 * time.Second)})
	if d := p.blocked.Sub(now); d != 5*time.Second {
		t.Fatalf("after a good read: %s", d)
	}
}
