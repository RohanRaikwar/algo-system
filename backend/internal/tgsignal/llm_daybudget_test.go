package tgsignal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A real Groq tokens-per-day 429 body (production log, Dec 3 2026).
const tpd429 = `{"error":{"message":"Rate limit reached for model ` + "`qwen/qwen3.8-27b`" + ` in organization ` + "`org_x`" + ` service tier ` + "`on_demand`" + ` on tokens per day (TPD): Limit 200000, Used 199127, Requested 1215. Please try again in 2m27.744s. Need more tokens? Upgrade to Dev Tier today at https://console.groq.com/settings/billing","type":"tokens","code":"rate_limit_exceeded"}}`

func TestParseDayLimit(t *testing.T) {
	limit, used, wait := parseDayLimit(tpd429)
	if limit != 200000 || used != 199127 || wait != 2*time.Minute+27744*time.Millisecond {
		t.Fatalf("got %d %d %s", limit, used, wait)
	}
	// A per-minute limit is not a daily one.
	if l, _, _ := parseDayLimit(`on input tokens per minute (ITPM): Limit 7000, Used 6826, Requested 1125. Please try again in 8.15s.`); l != 0 {
		t.Fatalf("ITPM read as daily: %d", l)
	}
	// A short wait is at least a minute.
	if _, _, w := parseDayLimit(`per day (TPD): Limit 200000, Used 199548, Requested 700. Please try again in 28.08s.`); w != time.Minute {
		t.Fatalf("wait %s", w)
	}
}

func TestPostReadsDayLimit429(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(tpd429))
	}))
	defer srv.Close()
	_, err := NewOpenAIReader(srv.URL, "k", "m", "").Read(context.Background(), "hi", "")
	var re *rateError
	if !errors.As(err, &re) || re.dayLimit != 200000 || re.dayUsed != 199127 || re.dayWait < 2*time.Minute {
		t.Fatalf("err %v (%+v)", err, re)
	}
}

// dayReader answers like ctxReader with a usage count.
type dayReader struct{ ctxReader }

func (r *dayReader) Read(ctx context.Context, text, c string) (LLMResult, error) {
	res, err := r.ctxReader.Read(ctx, text, c)
	res.Usage.Total = 100
	return res, err
}

func TestNoiseSkipsProviderPastDayShare(t *testing.T) {
	a, b := &dayReader{}, &dayReader{}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.addProvider("a", a, llmLimits{TPD: 2000})
	s.addProvider("b", b, llmLimits{TPD: 2000})
	s.providers[0].day.add(1700, time.Now()) // a at 85 %

	if out := readOnce(t, s, prioNoise, "n1"); out.err != nil || out.res.Provider != "b" {
		t.Fatalf("noise read %+v", out)
	}
	// Trade reads still use a.
	for i, prio := range []llmPrio{prioExit, prioConfirm, prioNew} {
		if out := readOnce(t, s, prio, fmt.Sprintf("t%d", i)); out.err != nil || out.res.Provider != "a" {
			t.Fatalf("%s read %+v", prio, out)
		}
	}
	if got := s.providers[0].day.total(time.Now()); got != 1700+3*100 {
		t.Fatalf("a day use %d", got)
	}
	// a's day is used up now: b takes the trade reads too.
	if out := readOnce(t, s, prioExit, "t9"); out.err != nil || out.res.Provider != "b" {
		t.Fatalf("read past the limit %+v", out)
	}
}

func TestNoiseSkippedWhenEveryProviderPastDayShare(t *testing.T) {
	a := &dayReader{}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.addProvider("a", a, llmLimits{TPD: 1000})
	s.providers[0].day.add(800, time.Now())

	if out := readOnce(t, s, prioNoise, "n1"); out.err != ErrLLMDaySaved || out.n != 1 {
		t.Fatalf("noise read %+v", out)
	}
	if a.calls.Load() != 0 {
		t.Fatalf("a read %d times", a.calls.Load())
	}
	if out := readOnce(t, s, prioExit, "e1"); out.err != nil || out.res.Provider != "a" {
		t.Fatalf("exit read %+v", out)
	}
	// No limit known: no gate.
	s.providers[0].dayLimit = 0
	if out := readOnce(t, s, prioNoise, "n2"); out.err != nil {
		t.Fatalf("noise read without a limit %+v", out)
	}
}

func TestDayLimit429BlocksProviderAndLearnsLimit(t *testing.T) {
	a := &ctxReader{err: &rateError{wait: 3 * time.Second, err: errors.New("HTTP 429"), dayLimit: 200000, dayUsed: 199500, dayWait: 5 * time.Minute}}
	b := &ctxReader{}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.addProvider("a", a, llmLimits{})
	s.addProvider("b", b, llmLimits{})

	if out := readOnce(t, s, prioConfirm, "c1"); out.err != nil || out.res.Provider != "b" {
		t.Fatalf("read %+v", out)
	}
	pa := s.providers[0]
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if pa.dayLimit != 200000 || pa.day.total(now) != 199500 {
		t.Fatalf("limit %d used %d", pa.dayLimit, pa.day.total(now))
	}
	if left := pa.blocked.Sub(now); left < 4*time.Minute {
		t.Fatalf("blocked only %s", left)
	}
	if st := s.providers[0]; !st.dayFull(noiseDayPct, now) {
		t.Fatal("a not day-full")
	}
}

func TestDayUseRollsOver(t *testing.T) {
	var d dayUse
	t0 := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	d.add(100, t0)
	d.add(50, t0.Add(23*time.Hour))
	if got := d.total(t0.Add(23 * time.Hour)); got != 150 {
		t.Fatalf("total %d", got)
	}
	if got := d.total(t0.Add(24 * time.Hour)); got != 50 {
		t.Fatalf("total after a day %d", got)
	}
	d.raiseTo(500, t0.Add(24*time.Hour))
	if got := d.total(t0.Add(24 * time.Hour)); got != 500 {
		t.Fatalf("raised %d", got)
	}
}

// A schema rejection is asked again in plain JSON mode, keys named.
func TestRejectedGenerationRetriesInJSONObjectMode(t *testing.T) {
	type sent struct {
		ResponseFormat struct {
			Type string `json:"type"`
		} `json:"response_format"`
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	var reqs []sent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req sent
		_ = json.NewDecoder(r.Body).Decode(&req)
		reqs = append(reqs, req)
		if len(reqs) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":{"message":"Failed to generate JSON.","code":"json_validate_failed","failed_generation":"{\".Order"}}`))
			return
		}
		b, _ := json.Marshal(LLMResult{Kind: "noise", Action: "none", Confidence: "high"})
		out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(b)}, "finish_reason": "stop"}}})
		w.Write(out)
	}))
	defer srv.Close()
	res, err := NewOpenAIReader(srv.URL, "k", "m", "").Read(context.Background(), "hello", "")
	if err != nil || res.Kind != "noise" {
		t.Fatalf("read %+v %v", res, err)
	}
	if len(reqs) != 2 || reqs[0].ResponseFormat.Type != "json_schema" || reqs[1].ResponseFormat.Type != "json_object" {
		t.Fatalf("requests %+v", reqs)
	}
	if sys := reqs[1].Messages[0].Content; !strings.Contains(sys, "exactly these keys: english, kind,") {
		t.Fatalf("system prompt lacks the keys: %q", sys[max(0, len(sys)-200):])
	}
}

// A reply with an unknown kind is a bad reply, asked again.
func TestInvalidReadingRetried(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		content := `{"kind":"kind_new_call"}`
		if n > 1 {
			b, _ := json.Marshal(LLMResult{Kind: "follow_up", Action: "exit", Confidence: "high"})
			content = string(b)
		}
		out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": content}, "finish_reason": "stop"}}})
		w.Write(out)
	}))
	defer srv.Close()
	res, err := NewOpenAIReader(srv.URL, "k", "m", "").Read(context.Background(), "exit now", "")
	if err != nil || res.Action != "exit" || n != 2 {
		t.Fatalf("read %+v %v calls=%d", res, err, n)
	}
}

func TestReadingValid(t *testing.T) {
	for _, c := range []struct {
		r  LLMResult
		ok bool
	}{
		{LLMResult{Kind: "new_call", OptionType: "CE", Action: "none", Confidence: "high"}, true},
		{LLMResult{Kind: "noise"}, true},
		{LLMResult{Kind: "kind_new_call"}, false},
		{LLMResult{Kind: "follow_up", Action: "sell"}, false},
		{LLMResult{Kind: "noise", Confidence: "sure"}, false},
		{LLMResult{Kind: "new_call", OptionType: "XX"}, false},
	} {
		err := c.r.valid()
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, errBadJSON)) {
			t.Errorf("%+v: %v", c.r, err)
		}
	}
}
