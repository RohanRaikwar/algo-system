package tgsignal

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

const testVerifyMax = 30 * time.Millisecond

// The LLM does not answer: an "Active" held for the call's check is sent
// after verifyMax, and one that comes later goes out at once.
func TestVerifyMaxReleasesHeldActive(t *testing.T) {
	r := &scriptReader{gate: make(chan struct{}), res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.verifyMax = testVerifyMax
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.dispatch(reply(2, 1, "Active"), tNow)
	waitFor(t, "held Active sent", func() bool { _, f := s.counts(); return f == 1 })
	close(r.gate)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGActivate) {
		t.Fatalf("follow-ups %v", got)
	}
}

// The check comes back after verifyMax and disagrees: a call the caller has
// not confirmed is cancelled, a confirmed one is kept.
func TestVerifyMaxLateDisagreement(t *testing.T) {
	for _, active := range []bool{false, true} {
		r := &scriptReader{gate: make(chan struct{}), res: func(string, string) (LLMResult, error) {
			return llmCall(22750, "PE", "191", "172"), nil
		}}
		h, s, j := newPipeline(t, r, true)
		h.verifyMax = testVerifyMax
		h.r.dispatch(msg(1, realCall), tNow)
		waitFor(t, "check given up", func() bool {
			tc := h.ctxs.byCall(42, 1)
			return tc != nil && h.ctxs.isVerified(tc)
		})
		want := string(model.TGCancel)
		if active {
			h.r.dispatch(reply(2, 1, "Active"), tNow)
			waitFor(t, "Active", func() bool { _, f := s.counts(); return f == 1 })
			want = string(model.TGActivate)
		}
		close(r.gate)
		h.r.waitIdle()
		if got := s.actions(); len(got) != 1 || got[0] != want {
			t.Fatalf("active=%v: follow-ups %v, want %s", active, got, want)
		}
		if v, _ := verdictOf(t, j, 1); v != VerdictDisagree {
			t.Fatalf("active=%v: verdict %s", active, v)
		}
	}
}

// Buy on price: the call is published after verifyMax, once, and a late
// disagreement cancels it while it is not bought.
func TestVerifyMaxPriceChannel(t *testing.T) {
	for _, disagree := range []bool{false, true} {
		r := &scriptReader{gate: make(chan struct{}), res: func(text, ctx string) (LLMResult, error) {
			if disagree {
				return llmCall(22750, "PE", "195", "182"), nil
			}
			return agreeing(text, ctx)
		}}
		h, s, _ := newPipeline(t, r, true)
		h.chats.setPrice([]int64{42})
		h.verifyMax = testVerifyMax
		h.r.dispatch(msg(1, realCall), tNow)
		waitFor(t, "call published", func() bool { c, _ := s.counts(); return c == 1 })
		close(r.gate)
		h.r.waitIdle()
		want := ""
		if disagree {
			want = string(model.TGCancel)
		}
		if got := strings.Join(s.actions(), ","); got != want {
			t.Fatalf("disagree=%v: follow-ups %q, want %q", disagree, got, want)
		}
		if c, _ := s.counts(); c != 1 {
			t.Fatalf("disagree=%v: %d calls", disagree, c)
		}
	}
}

// Buy on price: a check that never started (every provider's breaker open)
// is an outage, not a disagreement: the call is published.
func TestPriceChannelStaleCheckPublishes(t *testing.T) {
	r := &scriptReader{res: func(string, string) (LLMResult, error) { return LLMResult{}, ErrLLMStale }}
	h, s, _ := newPipeline(t, r, true)
	h.chats.setPrice([]int64{42})
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 {
		t.Fatalf("%d calls, want the regex call", c)
	}
}
