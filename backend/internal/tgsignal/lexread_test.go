package tgsignal

import (
	"context"
	"strings"
	"testing"

	"trading-systemv1/internal/model"
)

// Hindi typed in English letters acts locally on a held call when the
// whole post is one instruction; a negated one never acts.
func TestLexiconLocalReads(t *testing.T) {
	for _, tc := range []struct {
		text string
		want model.TGFollowUpAction // "" = no follow-up
	}{
		{"bhai abhi bahar aa jao", model.TGExit},
		{"sab log nikal lo", model.TGExit},
		{"sl lag gaya", model.TGSLHit},
		{"saare target done", model.TGTargetHit},
		{"exiiiit", model.TGExit},
		{"exit mat karo", ""},
		{"abhi exit nahi", ""},
		{"don't exit", ""},
	} {
		t.Run(tc.text, func(t *testing.T) {
			h, s, _ := newTestHandler(t, nil)
			h.onMessage(context.Background(), msg(1, realCall), tNow)
			h.ctxs.outcome("42:1", TGEventEntered, tNow)
			h.onMessage(context.Background(), reply(2, 1, tc.text), tNow)
			switch {
			case tc.want == "" && len(s.follows) != 0:
				t.Fatalf("acted: %+v", s.follows)
			case tc.want != "" && (len(s.follows) != 1 || s.follows[0].Action != tc.want):
				t.Fatalf("follow-ups %+v, want %s", s.follows, tc.want)
			}
		})
	}
}

// A post the lexicon reads but not strictly goes to the LLM with the
// rule reading as a hint.
func TestLexiconHintInPrompt(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, _, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	r.res = LLMResult{Kind: "noise", Action: "none", Confidence: "high", AboutCall: true}
	h.onMessage(context.Background(), reply(2, 1, "exit kar do sab gold se"), tNow)
	if !strings.Contains(r.reply, "Rule read of the new message (a hint; you decide): EXIT (exit kar)") {
		t.Fatalf("prompt lacks the rule hint:\n%s", r.reply)
	}
}

// The LLM gate opens for lexicon words the old keyword list lacked.
func TestNeedsLLMLexicon(t *testing.T) {
	for text, want := range map[string]bool{"bahar aa jao sab": true, "aadha nikalo": true, "pakad ke rakho": true,
		"good morning sabko": false} {
		if got := needsLLM(text, false); got != want {
			t.Errorf("needsLLM(%q) = %v, want %v", text, got, want)
		}
	}
}
