package tgsignal

import (
	"errors"
	"strings"
	"testing"
)

// On a buy-on-price channel nothing waits for the caller, so a regex call
// is published only after the LLM agrees (Dec 8, chat 1229490141).
func TestPriceChannelCallPublishedAfterLLM(t *testing.T) {
	r := &scriptReader{gate: make(chan struct{}), res: agreeing}
	h, s, j := newPipeline(t, r, true)
	h.chats.setPrice([]int64{42})
	h.r.dispatch(msg(1, realCall), tNow)
	waitFor(t, "LLM read", func() bool { return r.n() == 1 })
	if c, _ := s.counts(); c != 0 {
		t.Fatal("call published before the LLM check")
	}
	close(r.gate)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 || s.calls[0].Source != "AGREE" {
		t.Fatalf("calls %+v", s.calls)
	}
	if v, reason := verdictOf(t, j, 1); v != VerdictSent || !strings.HasPrefix(reason, "buy on price") {
		t.Fatalf("journal %s %q", v, reason)
	}
}

// An LLM outage still publishes the regex call; a disagreement drops it.
func TestPriceChannelLLMDownAndDisagree(t *testing.T) {
	r := &scriptReader{res: func(string, string) (LLMResult, error) { return LLMResult{}, errors.New("all providers down") }}
	h, s, _ := newPipeline(t, r, false)
	h.chats.setPrice([]int64{42})
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 {
		t.Fatalf("LLM down: %d calls, want the regex call", c)
	}

	r2 := &scriptReader{res: func(string, string) (LLMResult, error) {
		return llmCall(22750, "PE", "195", "182"), nil // another entry
	}}
	h2, s2, _ := newPipeline(t, r2, false)
	h2.chats.setPrice([]int64{42})
	h2.r.dispatch(msg(1, realCall), tNow)
	h2.r.waitIdle()
	if c, _ := s2.counts(); c != 0 {
		t.Fatalf("disagreement published %+v", s2.calls)
	}
}

// A confirmation channel keeps arming on the regex at once.
func TestConfirmChannelStillArmsFirst(t *testing.T) {
	r := &scriptReader{gate: make(chan struct{}), res: agreeing}
	h, s, _ := newPipeline(t, r, false)
	h.r.dispatch(msg(1, realCall), tNow)
	waitFor(t, "arm", func() bool { c, _ := s.counts(); return c == 1 })
	close(r.gate)
	h.r.waitIdle()
}
