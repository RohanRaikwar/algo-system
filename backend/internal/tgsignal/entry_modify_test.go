package tgsignal

import (
	"context"
	"slices"
	"testing"

	"trading-systemv1/internal/model"
)

func TestLocalEntryModify(t *testing.T) {
	for text, want := range map[string]struct {
		entry   int64
		targets []int64
	}{
		"Entry modify 215\nTG 225/250/280": {21500, []int64{22500, 25000, 28000}},
		"Entry modify 215":                 {21500, nil},
		"modify entry @ 215":               {21500, nil},
		"New entry: ₹212.5":                {21250, nil},
		"entry changed to 215\nTGT 230":    {21500, []int64{23000}},
		"Entry modify 215\nTG 205/250":     {21500, []int64{25000}}, // 205 is not above the new entry
		"wait for entry":                   {0, nil},
		"Entry 215 se upar":                {0, nil},
	} {
		e, tg := localEntryModify(text)
		if e != want.entry || !slices.Equal(tg, want.targets) {
			t.Errorf("localEntryModify(%q) = %d %v, want %d %v", text, e, tg, want.entry, want.targets)
		}
	}
}

// The case of call 5763: the caller replies "Entry modify 215 / TG
// 225/250/280" to a call still waiting. The new entry and the targets go
// out at once; targets are checked against the new entry, not the old.
func TestEntryModifyReply(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	r.res = LLMResult{Kind: "follow_up", Action: "modify_entry", Trigger: "175", Targets: []string{"185", "200", "220"}, Confidence: "high", AboutCall: true}
	n := len(s.follows)
	h.onMessage(context.Background(), reply(2, 1, "Entry modify 175\nTG 185/200/220"), tNow)
	if len(s.follows) != n+1 {
		t.Fatalf("follow-ups %+v", s.follows)
	}
	f := s.follows[n]
	if f.Action != model.TGModifyEntry || f.NewEntryPaise != 17500 || !slices.Equal(f.Targets, []int64{18500, 20000, 22000}) || f.CallKey() != "42:1" {
		t.Fatalf("modify_entry %+v", f)
	}
	tc, _ := h.ctxs.link(inMsg{ChatID: 42, MsgID: 999, ReplyTo: 1}, tNow)
	if tc == nil || tc.call.TriggerPaise != 17500 || tc.call.SLPaise != 18200-1600 {
		t.Fatalf("trade context call %+v", tc)
	}
}

// A call already bought keeps its levels.
func TestEntryModifyHeldIgnored(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	n := len(s.follows)
	h.onMessage(context.Background(), reply(2, 1, "Entry modify 175"), tNow)
	if len(s.follows) != n {
		t.Fatalf("follow-up sent for a held call: %+v", s.follows[n:])
	}
}

// A wordy entry change the regex cannot read: the LLM's modify_entry.
func TestLLMEntryModify(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	r.res = LLMResult{Kind: "follow_up", Action: "modify_entry", Trigger: "175", Targets: []string{"170", "200"}, Confidence: "high", AboutCall: true}
	n := len(s.follows)
	h.onMessage(context.Background(), reply(2, 1, "bhai isme entry ab 175 ke paas lena, target 200"), tNow)
	if len(s.follows) != n+1 {
		t.Fatalf("follow-ups %+v", s.follows)
	}
	if f := s.follows[n]; f.Action != model.TGModifyEntry || f.NewEntryPaise != 17500 || !slices.Equal(f.Targets, []int64{20000}) {
		t.Fatalf("modify_entry %+v", f)
	}
}

func TestFollowUpModifyEntryWithoutEntryIsSetTargets(t *testing.T) {
	f := LLMResult{Kind: "follow_up", Action: "modify_entry", Targets: []string{"225", "250"}}.FollowUp()
	if f.Action != model.TGSetTargets || !slices.Equal(f.Targets, []int64{22500, 25000}) {
		t.Fatalf("%+v", f)
	}
	if err := (LLMResult{Kind: "follow_up", Action: "modify_entry"}).valid(false); err != nil {
		t.Fatal(err)
	}
}
