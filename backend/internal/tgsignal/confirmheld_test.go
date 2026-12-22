package tgsignal

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// heldPosts posts texts, unreplied, while the call is held and not yet
// confirmed (bought on price).
func heldPosts(t *testing.T, texts ...string) []string {
	t.Helper()
	h, s, _ := newPipeline(t, &scriptReader{res: readsActivate}, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventArmed, tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow.Add(time.Second))
	for i, x := range texts {
		m, at := msg(3+i, x), tNow.Add(time.Minute)
		m.Sent = at
		h.r.dispatch(m, at)
		h.r.waitIdle()
	}
	return s.actions()
}

// "Active" and a price at the entry mean the same: the trade is confirmed.
// Sent once, so stratengine remembers it.
func TestConfirmationSentWhileHeld(t *testing.T) {
	for _, x := range [][]string{{"Active"}, {"Active 191"}, {"191😍😍"}, {"Active", "191😍", "192😍"}} {
		if got := heldPosts(t, x...); len(got) != 1 || got[0] != string(model.TGActivate) {
			t.Errorf("%q: follow-ups %v, want one activate", x, got)
		}
	}
	// The LLM's reading alone does not mark a held trade confirmed.
	if got := heldPosts(t, "Trade is on guys"); len(got) != 0 {
		t.Errorf("LLM reading confirmed a held trade: %v", got)
	}
}

// A trade already confirmed sends nothing more, also after a restart.
func TestConfirmedHeldSendsNothing(t *testing.T) {
	cs := newContexts()
	tc, _ := cs.open(model.TGSignal{ChatID: 42, MsgID: 7, TriggerPaise: 6000, SLPaise: 4500}, true, tNow)
	for _, e := range []string{TGEventArmed, TGEventEntered, TGEventConfirmedHeld} {
		cs.outcome("42:7", e, tNow)
	}
	if cs.claimActivate(tc) || tc.state != TGEventEntered {
		t.Fatalf("confirmed trade confirmed again, state %s", tc.state)
	}
}
