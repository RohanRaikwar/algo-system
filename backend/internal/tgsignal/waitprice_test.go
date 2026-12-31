package tgsignal

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Dec 10 LIVELONG HARI #193216: "Wait for price" posted without a reply
// on the chat's latest open call is a wait_price follow-up.
func TestWaitPriceOnOnlyOpenCall(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.r.dispatch(msg(2, "Wait for price"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGWaitPrice) {
		t.Fatalf("follow-ups %v", got)
	}
}

func TestWaitPriceNoOpenCall(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(2, "Wait for price"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 0 {
		t.Fatalf("follow-ups without a call: %v", got)
	}
}

func TestReWaitPrice(t *testing.T) {
	for _, txt := range []string{"Wait for price", "wait for price 🙏", "WAIT FOR ENTRY", "Price ka wait karo", "abhi nahi lena"} {
		if !reWaitPrice.MatchString(txt) {
			t.Errorf("%q not read", txt)
		}
	}
	for _, txt := range []string{"Wait for price 215 then buy above", "Don't wait, buy now", "waiting for target"} {
		if reWaitPrice.MatchString(txt) {
			t.Errorf("%q read as wait for price", txt)
		}
	}
}

// A call re-armed after its trade: its EXIT may arrive after the ARMED
// (each outcome publishes on its own goroutine). The late EXIT is stale
// and the caller's Active is sent.
func TestReArmBeatsLateExit(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.ctxs.outcome("42:1", TGEventArmed, tNow.Add(2*time.Millisecond))
	h.ctxs.outcome("42:1", TGEventExit, tNow.Add(time.Millisecond))
	tc, _ := h.ctxs.link(reply(3, 1, ""), tNow)
	if tc == nil || h.ctxs.isClosed(tc) || h.ctxs.isHeld(tc) {
		t.Fatal("re-armed call closed or held")
	}
	h.r.dispatch(reply(3, 1, "Active"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGActivate) {
		t.Fatalf("follow-ups %v", got)
	}
}

// The first ARMED arriving after the ENTERED it came before keeps the
// call held.
func TestStaleArmedKeepsHeld(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, _, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.ctxs.outcome("42:1", TGEventArmed, tNow.Add(-time.Millisecond))
	tc, _ := h.ctxs.link(reply(3, 1, ""), tNow)
	if tc == nil || !h.ctxs.isHeld(tc) {
		t.Fatal("stale ARMED re-opened a held call")
	}
}

// Dec 10 #193218: "Active 191" (the caller's word and entry) confirms a
// call armed again after its first trade.
func TestReArmedActiveWithPrice(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.ctxs.outcome("42:1", TGEventExit, tNow.Add(time.Millisecond))
	h.ctxs.outcome("42:1", TGEventArmed, tNow.Add(2*time.Millisecond))
	h.r.dispatch(reply(3, 1, "Active 191"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGActivate) {
		t.Fatalf("follow-ups %v", got)
	}
}

// An unreplied "Active 191" confirms a call armed again after its trade.
func TestReArmedActiveUnreplied(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.ctxs.outcome("42:1", TGEventExit, tNow.Add(time.Millisecond))
	h.ctxs.outcome("42:1", TGEventArmed, tNow.Add(2*time.Millisecond))
	h.r.dispatch(msg(3, "Active 191"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGActivate) {
		t.Fatalf("follow-ups %v", got)
	}
}

// After a stop loss the call is over: the caller's Active is not sent, as a
// reply or not.
func TestActiveAfterStopLossNotSent(t *testing.T) {
	for _, m := range []inMsg{reply(3, 1, "Active"), msg(3, "Active"), reply(3, 1, "Active 191")} {
		r := &scriptReader{res: agreeing}
		h, s, _ := newPipeline(t, r, true)
		h.r.dispatch(msg(1, realCall), tNow)
		h.r.waitIdle()
		h.ctxs.outcome("42:1", TGEventEntered, tNow)
		h.ctxs.outcome("42:1", TGEventExit, tNow.Add(time.Millisecond))
		h.r.dispatch(m, tNow.Add(time.Second))
		h.r.waitIdle()
		if got := s.actions(); len(got) != 0 {
			t.Fatalf("%q sent %v", m.Text, got)
		}
	}
}
