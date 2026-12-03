package tgsignal

import (
	"strings"
	"testing"

	"trading-systemv1/internal/model"
)

func edited(id int, text string) inMsg {
	m := msg(id, text)
	m.Edited, m.Posted = true, tNow
	return m
}

// The call edited into a non-call before we bought: cancelled.
func TestEditCallWithdrawnCancels(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.r.dispatch(edited(1, "❌ avoid this call"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGCancel) || s.follows[0].CallKey() != "42:1" {
		t.Fatalf("follow-ups %v", got)
	}
}

// An edit after our entry filled that does not say exit or cancel: the
// trade is kept, the edit noted.
func TestEditCallWithdrawnAfterFillKeeps(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	var notes []string
	h.note = func(_, line string) { notes = append(notes, line) }
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventFilled, tNow)
	h.r.dispatch(edited(1, "call galat thi, ignore"), tNow)
	h.r.waitIdle()
	if len(s.actions()) != 0 {
		t.Fatalf("follow-ups %v", s.actions())
	}
	if !strings.Contains(strings.Join(notes, "|"), "CALL_EDITED_IN_TRADE") {
		t.Fatalf("notes %v", notes)
	}
}

// A deleted waiting call is cancelled.
func TestDeletedCallCancels(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.r.deleted(42, []int{1}, tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGCancel) {
		t.Fatalf("follow-ups %v", got)
	}
}

// "Active" edited into "not active yet" after it acted: no second action,
// the change is reported.
func TestEditedActiveReported(t *testing.T) {
	r := &scriptReader{res: func(text, ctxText string) (LLMResult, error) {
		if text == "Abi active nhi hua wait karo" {
			return LLMResult{Kind: "noise", Action: "none", Confidence: "high", AboutCall: true, Reason: "not active"}, nil
		}
		return agreeing(text, ctxText)
	}}
	h, s, _ := newPipeline(t, r, true)
	var notes []string
	h.note = func(_, line string) { notes = append(notes, line) }
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.r.dispatch(reply(2, 1, "Active"), tNow)
	h.r.waitIdle()
	e := reply(2, 1, "Abi active nhi hua wait karo")
	e.Edited, e.Posted = true, tNow
	h.r.dispatch(e, tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGActivate) {
		t.Fatalf("follow-ups %v", got)
	}
	if !strings.Contains(strings.Join(notes, "|"), "FOLLOW_UP_EDITED: was activate") {
		t.Fatalf("notes %v", notes)
	}
}

// A dropped call that the caller edits and stratengine arms again is live:
// its context opens again, so a price post at the entry confirms it.
func TestEditReArmsClosedCall(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventDropped, tNow)
	h.r.dispatch(reply(2, 1, "195"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 0 {
		t.Fatalf("closed call: follow-ups %v", got)
	}

	h.r.dispatch(edited(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventArmed, tNow)
	tc, _ := h.ctxs.link(reply(3, 1, ""), tNow)
	if tc == nil || h.ctxs.isClosed(tc) {
		t.Fatal("re-armed call still closed")
	}
	h.r.dispatch(reply(3, 1, "195 🔥"), tNow)
	h.r.waitIdle()
	h.r.dispatch(reply(4, 1, "Active"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGActivate) {
		t.Fatalf("follow-ups %v, want one activate", got)
	}
}

func TestApplyArmedReopens(t *testing.T) {
	tc := &tradeCtx{}
	tc.apply(TGEventActive, tNow)
	tc.apply(TGEventArmed, tNow) // open call: only the state changes
	if !tc.active || tc.closed {
		t.Fatalf("armed on open call: %+v", tc)
	}
	tc.apply(TGEventExit, tNow)
	tc.apply(TGEventArmed, tNow)
	if tc.closed || tc.active || tc.state != TGEventArmed {
		t.Fatalf("not re-opened: %+v", tc)
	}
}

// Words on a closed call are read by the LLM for the dashboard and never
// acted on.
func TestClosedCallReplyReadNotApplied(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, j := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventDropped, tNow)
	n := r.n()
	h.r.dispatch(reply(2, 1, "Active nhi hua"), tNow)
	h.r.waitIdle()
	if r.n() != n+1 || len(s.actions()) != 0 {
		t.Fatalf("LLM reads %d (want %d), follow-ups %v", r.n(), n+1, s.actions())
	}
	var reason, llm string
	if err := j.db.QueryRow(`SELECT reason, llm FROM messages WHERE msg_id = 2`).Scan(&reason, &llm); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "call 1 is closed") || !strings.Contains(reason, "not applied") || llm == "" {
		t.Fatalf("reason %q llm %q", reason, llm)
	}
	// A bare price on a closed call needs no read.
	h.r.dispatch(reply(3, 1, "130🔥"), tNow)
	h.r.waitIdle()
	if r.n() != n+1 {
		t.Fatalf("price post read by the LLM")
	}
}

// The pattern read missed the caller's targets (unknown wording): after
// the LLM agrees with the call, its targets go to the armed call.
func TestLLMTargetsFillMissedTargets(t *testing.T) {
	const call = "BUY NIFTY PE 22750 ABOVE 191 SL 182 upside 202 / 221"
	r := &scriptReader{res: func(text, _ string) (LLMResult, error) {
		if text == call {
			return llmCall(22750, "PE", "191", "182"), nil // targets 202, 221
		}
		return LLMResult{Kind: "noise", Action: "none", Confidence: "high"}, nil
	}}
	h, s, _ := newPipeline(t, r, true)
	h.defs = Defaults{TargetPoints: map[string][]int64{"NIFTY": {10}}}
	h.r.dispatch(msg(1, call), tNow)
	h.r.waitIdle()
	got := s.actions()
	if len(got) != 1 || got[0] != string(model.TGSetTargets) {
		t.Fatalf("follow-ups %v", got)
	}
	f := s.follows[0]
	if f.CallKey() != "42:1" || len(f.Targets) != 2 || f.Targets[0] != 20200 || f.Targets[1] != 22100 {
		t.Fatalf("set_targets %+v", f)
	}
}

func TestBetterTargets(t *testing.T) {
	rx := model.TGSignal{TriggerPaise: 25000, Targets: []int64{26000}, TargetsDefault: true}
	if got := betterTargets(rx, []int64{26000, 29000}, 0); len(got) != 2 {
		t.Fatalf("default targets not replaced: %v", got)
	}
	if got := betterTargets(rx, []int64{24000}, 0); got != nil {
		t.Fatalf("target below entry taken: %v", got)
	}
	own := model.TGSignal{TriggerPaise: 25000, Targets: []int64{26000, 29000}}
	if got := betterTargets(own, []int64{26000, 29000}, 0); got != nil {
		t.Fatalf("same targets resent: %v", got)
	}
	if got := betterTargets(own, []int64{26000, 29000, 31000}, 0); len(got) != 3 {
		t.Fatalf("more targets not taken: %v", got)
	}
	if got := betterTargets(own, []int64{27000}, 0); got != nil {
		t.Fatalf("fewer LLM targets replaced the caller's: %v", got)
	}
}
