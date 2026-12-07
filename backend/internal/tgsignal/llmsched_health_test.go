package tgsignal

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ctxReader answers after delay (or when ctx ends) with err or a noise
// reading.
type ctxReader struct {
	delay time.Duration
	err   error
	calls atomic.Int32
}

func (r *ctxReader) Read(ctx context.Context, _, _ string) (LLMResult, error) {
	r.calls.Add(1)
	select {
	case <-time.After(r.delay):
	case <-ctx.Done():
		return LLMResult{}, &rateError{wait: 2 * time.Second, err: ctx.Err()}
	}
	if r.err != nil {
		return LLMResult{}, r.err
	}
	return LLMResult{Kind: "noise", Action: "none", Confidence: "high"}, nil
}

type readOut struct {
	res LLMResult
	err error
	n   int
}

func readOnce(t *testing.T, s *llmScheduler, prio llmPrio, text string) readOut {
	t.Helper()
	var mu sync.Mutex
	var out readOut
	done := make(chan struct{})
	s.submit(&llmJob{prio: prio, text: text, deadline: time.Now().Add(time.Minute), done: func(res LLMResult, err error) {
		mu.Lock()
		out.res, out.err = res, err
		out.n++
		mu.Unlock()
		close(done)
	}})
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("read never finished")
	}
	time.Sleep(20 * time.Millisecond) // a second done would show here
	mu.Lock()
	defer mu.Unlock()
	return out
}

var errSchema = fmt.Errorf("%w: HTTP 400: json_validate_failed", errBadGeneration)

func TestBadReplyMovesToNextProvider(t *testing.T) {
	a := &ctxReader{err: errSchema}
	b := &ctxReader{}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.addProvider("a", a, llmLimits{})
	s.addProvider("b", b, llmLimits{})
	out := readOnce(t, s, prioVerify, "m1")
	if out.err != nil || out.res.Provider != "b" || out.n != 1 {
		t.Fatalf("got %+v", out)
	}
	if a.calls.Load() != 1 || b.calls.Load() != 1 {
		t.Fatalf("calls a=%d b=%d", a.calls.Load(), b.calls.Load())
	}
}

func TestBadReplyEverywhereFails(t *testing.T) {
	a := &ctxReader{err: errSchema}
	b := &ctxReader{err: fmt.Errorf("%w (stop): x", errBadJSON)}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.addProvider("a", a, llmLimits{})
	s.addProvider("b", b, llmLimits{})
	out := readOnce(t, s, prioNew, "m2")
	if !isBadReply(out.err) || out.n != 1 {
		t.Fatalf("got %+v", out)
	}
	if a.calls.Load() != 1 || b.calls.Load() != 1 {
		t.Fatalf("calls a=%d b=%d, want 1 each", a.calls.Load(), b.calls.Load())
	}
}

func TestHedgeWinsOnSlowPrimary(t *testing.T) {
	a := &ctxReader{delay: 3 * time.Second}
	b := &ctxReader{delay: 10 * time.Millisecond}
	s := newLLMScheduler(llmLimits{Workers: 1, HedgeAfter: 50 * time.Millisecond})
	s.addProvider("a", a, llmLimits{})
	s.addProvider("b", b, llmLimits{})
	start := time.Now()
	out := readOnce(t, s, prioExit, "m3")
	if out.err != nil || out.res.Provider != "b" || out.n != 1 {
		t.Fatalf("got %+v", out)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("hedged read took %s", d)
	}
	st := s.stats()
	if st.Health[1].HedgeWins != 1 || st.Health[0].Fails != 0 {
		t.Fatalf("health %+v (the cancelled loser is not a failure)", st.Health)
	}
}

func TestNoHedgeForLowPriorityOrOneProvider(t *testing.T) {
	a := &ctxReader{delay: 150 * time.Millisecond}
	b := &ctxReader{}
	s := newLLMScheduler(llmLimits{Workers: 1, HedgeAfter: 20 * time.Millisecond})
	s.addProvider("a", a, llmLimits{})
	s.addProvider("b", b, llmLimits{})
	if out := readOnce(t, s, prioNoise, "m4"); out.err != nil || out.res.Provider != "a" || b.calls.Load() != 0 {
		t.Fatalf("noise read hedged: %+v b=%d", out, b.calls.Load())
	}
	one := newLLMScheduler(llmLimits{Workers: 1, HedgeAfter: 20 * time.Millisecond})
	c := &ctxReader{delay: 100 * time.Millisecond}
	one.addProvider("c", c, llmLimits{})
	if out := readOnce(t, one, prioExit, "m5"); out.err != nil || c.calls.Load() != 1 {
		t.Fatalf("one provider: %+v calls %d", out, c.calls.Load())
	}
}

func TestExitTimeoutMovesOn(t *testing.T) {
	old := prioTimeout[prioExit]
	prioTimeout[prioExit] = 100 * time.Millisecond
	defer func() { prioTimeout[prioExit] = old }()
	a := &ctxReader{delay: time.Hour}
	b := &ctxReader{}
	s := newLLMScheduler(llmLimits{Workers: 1}) // no hedge
	s.addProvider("a", a, llmLimits{})
	s.addProvider("b", b, llmLimits{})
	start := time.Now()
	out := readOnce(t, s, prioExit, "m6")
	if out.err != nil || out.res.Provider != "b" {
		t.Fatalf("got %+v", out)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %s", d)
	}
}

func TestSickProviderSkipped(t *testing.T) {
	a := &ctxReader{err: errSchema}
	b := &ctxReader{}
	s := newLLMScheduler(llmLimits{Workers: 1})
	s.addProvider("a", a, llmLimits{})
	s.addProvider("b", b, llmLimits{})
	for i := range healthMinReads {
		readOnce(t, s, prioNew, fmt.Sprintf("s%d", i))
	}
	if st := s.stats(); !st.Health[0].Sick {
		t.Fatalf("a not sick: %+v", st.Health)
	}
	n := a.calls.Load()
	if out := readOnce(t, s, prioNew, "after"); out.err != nil || out.res.Provider != "b" || a.calls.Load() != n {
		t.Fatalf("sick provider still read first: %+v", out)
	}
}

func TestIsBadReply(t *testing.T) {
	if !isBadReply(errSchema) || !isBadReply(fmt.Errorf("%w: x", errTruncated)) || isBadReply(errors.New("HTTP 401")) || isBadReply(&rateError{err: errors.New("429")}) {
		t.Fatal("isBadReply")
	}
}

// modelReader is a reader of one named model that gives a bad reply or a
// good one.
type modelReader struct {
	model string
	bad   bool
	calls atomic.Int32
}

func (r *modelReader) ModelName() string { return r.model }

func (r *modelReader) Read(context.Context, string, string) (LLMResult, error) {
	r.calls.Add(1)
	if r.bad {
		return LLMResult{}, fmt.Errorf("%w: action %q", errBadJSON, "buy")
	}
	return LLMResult{Kind: "noise", Action: "none", Confidence: "high"}, nil
}

// A bad reply moves the read to a provider of another model first, not
// to a second key of the model that just failed.
func TestSchedulerBadReplyTriesOtherModelFirst(t *testing.T) {
	s := newLLMScheduler(llmLimits{Workers: 1})
	a := &modelReader{model: "qwen", bad: true}
	b := &modelReader{model: "qwen", bad: true}
	c := &modelReader{model: "llama"}
	s.addProvider("key1", a, llmLimits{})
	s.addProvider("key2", b, llmLimits{})
	s.addProvider("key3", c, llmLimits{})
	out := readOnce(t, s, prioVerify, "SENSEX 84600 CE BUY ABOVE 380")
	if out.err != nil || out.res.Kind != "noise" {
		t.Fatalf("read %+v %v", out.res, out.err)
	}
	if a.calls.Load() != 1 || b.calls.Load() != 0 || c.calls.Load() != 1 {
		t.Fatalf("calls key1=%d key2=%d key3=%d, want 1/0/1", a.calls.Load(), b.calls.Load(), c.calls.Load())
	}
}

// namedCtxReader is a ctxReader of one named model.
type namedCtxReader struct {
	ctxReader
	model string
}

func (r *namedCtxReader) ModelName() string { return r.model }

// A slow read is hedged to another model first, not to a second key of
// the slow provider's model.
func TestHedgeGoesToOtherModel(t *testing.T) {
	a := &namedCtxReader{ctxReader{delay: 3 * time.Second}, "qwen"}
	b := &namedCtxReader{ctxReader{delay: 10 * time.Millisecond}, "qwen"}
	c := &namedCtxReader{ctxReader{delay: 10 * time.Millisecond}, "gemini"}
	s := newLLMScheduler(llmLimits{Workers: 1, HedgeAfter: 30 * time.Millisecond})
	s.addProvider("key1", a, llmLimits{})
	s.addProvider("key2", b, llmLimits{})
	s.addProvider("gemini", c, llmLimits{})
	out := readOnce(t, s, prioExit, "h1")
	if out.err != nil || out.res.Provider != "gemini" || b.calls.Load() != 0 {
		t.Fatalf("got %+v key2 calls %d", out, b.calls.Load())
	}

	// Only one model: the hedge still goes to its other key.
	a2 := &namedCtxReader{ctxReader{delay: 3 * time.Second}, "qwen"}
	b2 := &namedCtxReader{ctxReader{delay: 10 * time.Millisecond}, "qwen"}
	s2 := newLLMScheduler(llmLimits{Workers: 1, HedgeAfter: 30 * time.Millisecond})
	s2.addProvider("key1", a2, llmLimits{})
	s2.addProvider("key2", b2, llmLimits{})
	if out := readOnce(t, s2, prioExit, "h2"); out.err != nil || out.res.Provider != "key2" {
		t.Fatalf("same-model fallback: %+v", out)
	}
}
