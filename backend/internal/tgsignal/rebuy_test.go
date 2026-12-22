package tgsignal

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// readsActivate agrees with realCall and reads every other post as the
// caller's activation, as the LLM did with "Nifty entry" on 22 Dec.
func readsActivate(text, reply string) (LLMResult, error) {
	if text == realCall {
		return agreeing(text, reply)
	}
	return LLMResult{Kind: "follow_up", Action: "activate", Confidence: "high", AboutCall: true, Reason: "Entry confirmed"}, nil
}

// actionsAfter posts texts, unreplied, on a call waiting for the caller:
// its first time, or (rebuy) armed again after its trade was stopped out.
func actionsAfter(t *testing.T, rebuy bool, texts ...string) []string {
	t.Helper()
	h, s, _ := newPipeline(t, &scriptReader{res: readsActivate}, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventArmed, tNow)
	if rebuy {
		h.ctxs.outcome("42:1", TGEventEntered, tNow.Add(time.Second))
		h.ctxs.outcome("42:1", TGEventArmed, tNow.Add(time.Minute))
		h.ctxs.outcome("42:1", TGEventExit, tNow.Add(time.Minute-time.Millisecond))
	}
	for i, x := range texts {
		m, at := msg(3+i, x), tNow.Add(2*time.Minute)
		m.Sent = at
		h.r.dispatch(m, at)
		h.r.waitIdle()
	}
	return s.actions()
}

// 22 Dec TRADING MASTERMIND #129605: bought, stopped out, then the LLM
// read "Nifty entry" (the heading of the next call) as Active and the old
// call was bought again. After a sale only the caller's clear Active buys.
func TestRebuyNeedsClearActive(t *testing.T) {
	for _, x := range []string{"Nifty entry", "Trade is on guys", "Entry looks good now"} {
		if got := actionsAfter(t, true, x); len(got) != 0 {
			t.Errorf("%q bought a sold call again: %v", x, got)
		}
	}
	// A post not acted on does not use up the later clear Active.
	for _, x := range [][]string{{"Active"}, {"Active 191"}, {"Trade is on guys", "Active"}} {
		if got := actionsAfter(t, true, x...); len(got) != 1 || got[0] != string(model.TGActivate) {
			t.Errorf("%q: follow-ups %v, want one activate", x, got)
		}
	}
}

// A heading of the next trade confirms no call; the caller's words about
// the entry still do, by the LLM too, on a call not bought yet.
func TestTradeHeadingIsNotActive(t *testing.T) {
	for _, x := range []string{"Nifty entry", "SENSEX TRADE 🔥", "Bank Nifty call", "*Nifty 50 entry*"} {
		if got := actionsAfter(t, false, x); len(got) != 0 {
			t.Errorf("heading %q confirmed a call: %v", x, got)
		}
	}
	for _, x := range []string{"Entry active", "Entry done", "entry le lo", "Nifty entry active", "Trade is on guys"} {
		if got := actionsAfter(t, false, x); len(got) != 1 || got[0] != string(model.TGActivate) {
			t.Errorf("%q: follow-ups %v, want one activate", x, got)
		}
	}
}

// The mark comes from the call's events, whatever their time stamps: the
// journal's are all applied at once after a restart.
func TestRebuyMark(t *testing.T) {
	tc := &tradeCtx{}
	for _, ev := range []string{TGEventArmed, TGEventEntered, TGEventExit, TGEventArmed} {
		tc.apply(ev, tNow)
	}
	if tc.closed || !tc.rebuy {
		t.Fatalf("closed=%v rebuy=%v", tc.closed, tc.rebuy)
	}
	first := &tradeCtx{}
	for _, ev := range []string{TGEventArmed, TGEventDropped, TGEventArmed} {
		first.apply(ev, tNow)
	}
	if first.rebuy {
		t.Fatal("a call never bought is marked as bought")
	}
}
