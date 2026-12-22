package tgsignal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A real Groq requests-per-day 429 (Groq console log, Dec 16 2026).
const rpd429 = "{\"error\":{\"message\":\"Rate limit reached for model `qwen/qwen3.8-27b` in organization `org_x` service tier `on_demand` on requests per day (RPD): Limit 100, Used 100, Requested 1. Please try again in 14m24s. Need more tokens? Upgrade to Dev Tier today at https://console.groq.com/settings/billing\",\"type\":\"requests\",\"code\":\"rate_limit_exceeded\"}}"

// The daily request limit is read from the 429 and is not taken for a
// token limit.
func TestPostReadsDayRequests429(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "864")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(rpd429))
	}))
	defer srv.Close()
	_, err := NewOpenAIReader(srv.URL, "k", "m", "").Read(context.Background(), "hi", "")
	var re *rateError
	if !errors.As(err, &re) || re.dayLimit != 0 || re.rate.dayReqLimit != 100 || re.rate.dayReqLeft != 0 || re.dayWait != 14*time.Minute+24*time.Second {
		t.Fatalf("err %v (%+v)", err, re)
	}
}

// Groq's request headers count the day; another API's may count the minute.
func TestDayRequestHeadersOnlyFromGroq(t *testing.T) {
	h := http.Header{}
	h.Set("X-Ratelimit-Limit-Requests", "100")
	h.Set("X-Ratelimit-Remaining-Requests", "42")
	if r := readRate(h, true); r.dayReqLimit != 100 || r.dayReqLeft != 42 {
		t.Fatalf("groq %+v", r)
	}
	if r := readRate(h, false); r.dayReqLimit != 0 {
		t.Fatalf("other API %+v", r)
	}
}

func rpdError() error {
	return &rateError{wait: 20 * time.Second, err: errors.New("HTTP 429"), dayWait: 864 * time.Second,
		rate: rateInfo{dayReqLimit: 100}}
}

// A key out of requests is not asked again until one is free; the next
// provider answers the same read, and all later ones, at once.
func TestDayRequests429StopsAsking(t *testing.T) {
	a, b := &ctxReader{err: rpdError()}, &ctxReader{}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.addProvider("a", a, llmLimits{})
	s.addProvider("b", b, llmLimits{})
	var ahead atomic.Int64
	s.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	read := func(text string) {
		t.Helper()
		got := make(chan string, 1)
		s.submit(&llmJob{prio: prioVerify, text: text, deadline: time.Now().Add(time.Hour), done: func(res LLMResult, err error) {
			got <- fmt.Sprint(res.Provider, err)
		}})
		if g := <-got; g != "b<nil>" {
			t.Fatalf("%s: %s", text, g)
		}
	}
	for i := range 5 {
		read(fmt.Sprint("m", i))
		ahead.Add(int64(time.Minute)) // past the 20 s Retry-After cap
	}
	if n := s.stats().Health[0].Reads; n != 1 {
		t.Fatalf("the exhausted key was asked %d times", n)
	}
	ahead.Add(int64(10 * time.Minute)) // 14m24s are over: one request is free
	read("later")
	if st := s.stats().Health[0]; st.Reads != 2 || st.DayReqLimit != 100 {
		t.Fatalf("after the wait: %+v", st)
	}
}

// Every key out: the read fails at once, so the regex read goes out now
// instead of after a timeout, and the operator is told once.
func TestNoQuotaFailsAtOnce(t *testing.T) {
	a := &ctxReader{err: rpdError()}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.addProvider("a", a, llmLimits{})
	told := make(chan time.Duration, 4)
	s.onNoQuota = func(d time.Duration) { told <- d }
	start := time.Now()
	for i := range 2 {
		if out := readOnce(t, s, prioVerify, fmt.Sprint("m", i)); !errors.Is(out.err, ErrLLMNoQuota) {
			t.Fatalf("read %d: %+v", i, out)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("took %s", d)
	}
	if d := <-told; d < 14*time.Minute {
		t.Fatalf("told %s", d)
	}
	select {
	case <-told:
		t.Fatal("told twice")
	case <-time.After(50 * time.Millisecond):
	}
}

// Chat stops at half of the day's requests; trade reads use the rest.
func TestNoiseKeepsHalfTheDayRequests(t *testing.T) {
	a := &ctxReader{}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.addProvider("a", a, llmLimits{})
	s.providers[0].setDayReqs(100, 51, time.Now())
	if out := readOnce(t, s, prioNoise, "n1"); out.err != nil {
		t.Fatalf("first noise read %+v", out)
	}
	if out := readOnce(t, s, prioNoise, "n2"); !errors.Is(out.err, ErrLLMDaySaved) {
		t.Fatalf("noise past half %+v", out)
	}
	if out := readOnce(t, s, prioExit, "t1"); out.err != nil {
		t.Fatalf("trade read %+v", out)
	}
}

// 100 requests a day come back one every 14m24s. The one that comes back is
// for a trade read: chat and audits never take it, and after it the key is
// closed for another 14m24s.
func TestFreedRequestIsForTrades(t *testing.T) {
	for _, c := range []struct {
		prio llmPrio
		want error
	}{{prioNoise, ErrLLMDaySaved}, {prioAudit, ErrLLMNoQuota}, {prioExit, nil}} {
		a := &ctxReader{}
		s := newLLMScheduler(llmLimits{Workers: 1})
		s.addProvider("a", a, llmLimits{})
		s.providers[0].setDayReqs(100, 0, time.Now().Add(-865*time.Second))
		if out := readOnce(t, s, c.prio, "one"); !errors.Is(out.err, c.want) {
			t.Fatalf("%s on the freed request: %v, want %v", c.prio, out.err, c.want)
		}
		if c.want != nil {
			continue
		}
		if out := readOnce(t, s, c.prio, "two"); !errors.Is(out.err, ErrLLMNoQuota) {
			t.Fatalf("second read at once: %v", out.err)
		}
	}
}
