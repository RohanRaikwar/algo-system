package tgsignal

import (
	"testing"

	"trading-systemv1/internal/model"
)

func TestConfirmPrice(t *testing.T) {
	for text, want := range map[string]int64{
		"Buy at 121":          12100,
		"buy @ 115.5":         11550,
		"Active 215":          21500,
		"Active on 21":        2100,
		"121":                 12100,
		"Buy SENSEX 83300 CE": 0,
		"Active":              0,
	} {
		if got := confirmPrice(text); got != want {
			t.Errorf("%q: %d, want %d", text, got, want)
		}
	}
}

// "Active on 191" confirms without an LLM read, in the thread or not, and
// carries the price. While stratengine waits for that price, the caller's
// next Active counts again.
func TestActiveOnPrice(t *testing.T) {
	for _, m := range []inMsg{reply(3, 1, "Active on 191"), msg(3, "Active on 191")} {
		r := &scriptReader{res: agreeing}
		h, s, _ := newPipeline(t, r, true)
		h.r.dispatch(msg(1, realCall), tNow)
		h.r.waitIdle()
		n := r.n()
		h.r.dispatch(m, tNow)
		h.r.waitIdle()
		if got := s.actions(); len(got) != 1 || got[0] != string(model.TGActivate) || r.n() != n {
			t.Fatalf("follow-ups %v, LLM reads %d → %d", got, n, r.n())
		}
		h.ctxs.outcome("42:1", TGEventActiveWaitsPrice, tNow)
		h.r.dispatch(reply(4, 1, "Active"), tNow)
		h.r.waitIdle()
		if got := s.actions(); len(got) != 2 || got[1] != string(model.TGActivate) {
			t.Fatalf("second Active: %v", got)
		}
	}
}
