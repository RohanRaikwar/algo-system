package tgsignal

import (
	"errors"
	"testing"
)

// Model spellings of the enums are mapped before validation (Dec 7: a
// new call with action "buy" cancelled a good regex call).
func TestLLMNormalize(t *testing.T) {
	cases := []struct {
		in      LLMResult
		kind    string
		action  string
		opt     string
		wantBad bool
	}{
		{in: LLMResult{Kind: "new_call", Action: "buy", Confidence: "high", OptionType: "CE"}, kind: "new_call", action: "", opt: "CE"},
		{in: LLMResult{Kind: " New_Call ", Action: "BUY_ABOVE", Confidence: "High", OptionType: "call"}, kind: "new_call", action: "", opt: "CE"},
		{in: LLMResult{Kind: "call", Confidence: "medium", OptionType: "put"}, kind: "new_call", opt: "PE"},
		{in: LLMResult{Kind: "follow-up", Action: "Activated"}, kind: "follow_up", action: "activate"},
		{in: LLMResult{Kind: "follow_up", Action: "trail sl"}, kind: "follow_up", action: "move_sl"},
		{in: LLMResult{Kind: "follow_up", Action: "stop loss hit"}, kind: "follow_up", action: "sl_hit"},
		{in: LLMResult{Kind: "promo"}, kind: "noise"},
		// A follow-up "buy" is ambiguous (activation or a new call): bad.
		{in: LLMResult{Kind: "follow_up", Action: "buy"}, wantBad: true},
		{in: LLMResult{Kind: "maybe"}, wantBad: true},
	}
	for i, c := range cases {
		r := c.in
		r.normalize()
		err := r.valid(false)
		if c.wantBad {
			if !errors.Is(err, errBadJSON) {
				t.Errorf("%d: %+v valid, want bad", i, r)
			}
			continue
		}
		if err != nil || r.Kind != c.kind || r.Action != c.action || (c.opt != "" && r.OptionType != c.opt) {
			t.Errorf("%d: got kind=%q action=%q opt=%q err=%v", i, r.Kind, r.Action, r.OptionType, err)
		}
	}
}
