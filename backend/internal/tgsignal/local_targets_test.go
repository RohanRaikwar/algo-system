package tgsignal

import (
	"context"
	"slices"
	"testing"

	"trading-systemv1/internal/model"
)

func TestLocalTargets(t *testing.T) {
	const entry = 19100
	for text, want := range map[string][]int64{
		"TGT 210/230":           {21000, 23000},
		"Target 210, 230":       {21000, 23000},
		"targets: 210 230 250":  {21000, 23000, 25000},
		"New target 240":        {24000},
		"tg 210 & 230+":         {21000, 23000},
		"TGT 205.5/220":         {20550, 22000},
		"Target 2":              nil, // a target number, not a price
		"Target 210 ✅":          nil, // reached, not set
		"tgt 210 done":          nil,
		"TG1 DONE":              nil,
		"T1 done":               nil,
		"target 180":            nil, // below entry
		"target 210 rakho bhai": nil,
	} {
		if got := localTargets(text, entry); !slices.Equal(got, want) {
			t.Errorf("localTargets(%q) = %v, want %v", text, got, want)
		}
	}
}

// A reply giving the call's targets sends set_targets at once; the LLM
// audits it after.
func TestLocalTargetsReply(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	r.res = LLMResult{Kind: "follow_up", Action: "set_targets", Targets: []string{"210", "230"}, Confidence: "high", AboutCall: true}
	n := len(s.follows)
	h.onMessage(context.Background(), reply(2, 1, "TGT 210/230"), tNow)
	if len(s.follows) != n+1 {
		t.Fatalf("follow-ups %+v", s.follows)
	}
	f := s.follows[n]
	if f.Action != model.TGSetTargets || !slices.Equal(f.Targets, []int64{21000, 23000}) || f.CallKey() != "42:1" {
		t.Fatalf("set_targets %+v", f)
	}
}

// A wordy reply the regex cannot read: the LLM's set_targets is applied,
// only targets above the entry.
func TestLLMSetTargetsFollowUp(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	r.res = LLMResult{Kind: "follow_up", Action: "set_targets", Targets: []string{"150", "210", "230"}, Confidence: "high", AboutCall: true}
	n := len(s.follows)
	h.onMessage(context.Background(), reply(2, 1, "target ab 210 aur 230 rakho bhai"), tNow)
	if len(s.follows) != n+1 {
		t.Fatalf("follow-ups %+v", s.follows)
	}
	if f := s.follows[n]; f.Action != model.TGSetTargets || !slices.Equal(f.Targets, []int64{21000, 23000}) {
		t.Fatalf("set_targets %+v", f)
	}
}
