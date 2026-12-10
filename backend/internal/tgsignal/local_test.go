package tgsignal

import (
	"context"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

func TestLocalFormats(t *testing.T) {
	for _, c := range []struct {
		re   string
		text string
		want bool
	}{
		{"active", "Active ho gaya 🔥", true},
		{"active", "Entry active", true},
		{"active", "Entry done ✅", true},
		{"active", "Abhi le lo", true},
		{"active", "entry le lo abhi", true},
		{"active", "Abi active nhi hua h wait karna", false},
		{"active", "Active hone ka wait karna", false},
		{"active", "Entry le lo abhi, market strong hai", false},
		{"active", "done", false},
		{"ctc", "Sl ctc kar lena", true},
		{"ctc", "SL cost", true},
		{"ctc", "ctc sl", true},
		{"ctc", "Sl ctc kar lena, safe traders exit", false},
		{"ctc", "Abi ctc h", false},
		{"cancel", "Avoid", true},
		{"cancel", "cancel ❌", true},
		{"cancel", "avoid karo", true},
		{"cancel", "avoid gold today", false},
		{"step", "FIRST TG DONE ✅", true},
		{"step", "2ND TG DONE ✅", true},
		{"step", "1st target done ✔️", true},
		{"step", "Second target hit 🎯", true},
		{"step", "T1 done", true},
		{"step", "Target 2 achieved", true},
		{"step", "TG1 DONE", true},
		{"step", "All target done ✅", false},
		{"step", "All targets done", false},
		{"step", "First target done, exit all", false},
	} {
		var got bool
		switch c.re {
		case "active":
			got = reActive.MatchString(c.text)
		case "ctc":
			got = reLocalCTC.MatchString(c.text)
		case "cancel":
			got = reLocalCancel.MatchString(c.text)
		case "step":
			got = reTargetStep.MatchString(c.text)
		}
		if got != c.want {
			t.Errorf("%s %q = %v, want %v", c.re, c.text, got, c.want)
		}
	}
	for text, want := range map[string]int64{"sl 112 par le aao": 11200, "SL 195 pe kar lena": 19500, "sl 112": 0,
		"sl 112 par le aao bhai sab log":     11200, // fillers only (lexicon)
		"sl 112 par le aao, market weak hai": 0, "sl 112 par mat lao": 0} {
		if got := localSLAt(text); got != want {
			t.Errorf("localSLAt(%q) = %d, want %d", text, got, want)
		}
	}
}

// On a held call, "Sl ctc kar lena" moves the stop to the entry at once;
// the LLM only audits it after.
func TestLocalMoveSLToCost(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	r.res = LLMResult{Kind: "follow_up", Action: "move_sl", Confidence: "high", AboutCall: true}
	h.onMessage(context.Background(), reply(2, 1, "Sl ctc kar lena"), tNow)
	if len(s.follows) != 1 || s.follows[0].Action != model.TGMoveSL || s.follows[0].NewSLPaise != 19100 {
		t.Fatalf("follow-ups %+v", s.follows)
	}
}

// "Avoid" on a call not yet bought cancels it at once.
func TestLocalCancel(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	n := r.calls
	r.res = LLMResult{Kind: "follow_up", Action: "cancel", Confidence: "high", AboutCall: true}
	h.onMessage(context.Background(), reply(2, 1, "Avoid ❌"), tNow)
	if len(s.follows) != 1 || s.follows[0].Action != model.TGCancel || s.follows[0].CallKey() != "42:1" {
		t.Fatalf("follow-ups %+v", s.follows)
	}
	if r.calls != n+1 { // the audit read only
		t.Fatalf("LLM reads %d, want %d", r.calls, n+1)
	}
}

// A plain "Active" that replies to nothing confirms the chat's only open
// call at once, with no LLM read (a chat never has two calls open).
func TestLocalActiveOnOnlyCall(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	n := r.calls
	r.res = LLMResult{Kind: "noise", Action: "none", Confidence: "high"}
	h.onMessage(context.Background(), inMsg{ChatID: 42, MsgID: 2, Text: "Active", Sent: tNow}, tNow.Add(time.Second))
	if r.calls != n || len(activates(s)) != 1 {
		t.Fatalf("reads %d (want %d), activates %v", r.calls, n, activates(s))
	}
}

// Without an open call an unreplied "Active" does nothing.
func TestLocalActiveNoCall(t *testing.T) {
	r := &fakeReader{res: LLMResult{Kind: "noise", Action: "none", Confidence: "high"}}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), inMsg{ChatID: 42, MsgID: 2, Text: "Active", Sent: tNow}, tNow.Add(time.Second))
	if len(activates(s)) != 0 || len(s.follows) != 0 {
		t.Fatalf("activates %v, follow-ups %+v", activates(s), s.follows)
	}
}

// "FIRST TG DONE ✅" on a held call never closes it: no follow-up and no
// LLM read; the price ladder sells at T1 and keeps the rest.
func TestLocalTargetStepKeepsTrade(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	n := r.calls
	r.res = LLMResult{Kind: "follow_up", Action: "target_hit", Confidence: "high", AboutCall: true}
	for i, text := range []string{"FIRST TG DONE ✅", "2ND TG DONE ✅"} {
		h.onMessage(context.Background(), reply(2+i, 1, text), tNow)
	}
	if len(s.follows) != 0 || r.calls != n {
		t.Fatalf("follow-ups %+v, LLM reads %d (want %d)", s.follows, r.calls, n)
	}
	// "All target done" still closes it.
	h.onMessage(context.Background(), reply(4, 1, "All target done ✅"), tNow)
	if len(s.follows) != 1 || s.follows[0].Action != model.TGTargetHit {
		t.Fatalf("all done: %+v", s.follows)
	}
}

// Two calls open: an unreplied "Active" confirms the one posted last.
func TestLocalActiveLatestCall(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	r.res = llmCall(22800, "PE", "191", "182")
	h.onMessage(context.Background(), msg(5, strings.Replace(realCall, "22750", "22800", 1)), tNow)
	// Both calls wait for "Active": the latest is only a guess, so the
	// regex does not activate it; the LLM must say it is about that call.
	r.res = LLMResult{Kind: "noise", Action: "none", Confidence: "high"}
	h.onMessage(context.Background(), inMsg{ChatID: 42, MsgID: 6, Text: "Active", Sent: tNow}, tNow.Add(time.Second))
	if got := activates(s); len(got) != 0 {
		t.Fatalf("guess activated on the regex: %v", got)
	}
	r.res = LLMResult{Kind: "follow_up", Action: "activate", Confidence: "high", AboutCall: true, Reason: "active"}
	h.onMessage(context.Background(), inMsg{ChatID: 42, MsgID: 7, Text: "Active", Sent: tNow}, tNow.Add(2*time.Second))
	if got := activates(s); len(got) != 1 || got[0] != "42:7→42:5" {
		t.Fatalf("activates %v", got)
	}
}
