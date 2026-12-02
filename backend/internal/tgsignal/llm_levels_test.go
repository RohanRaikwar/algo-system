package tgsignal

import (
	"slices"
	"testing"

	"trading-systemv1/internal/model"
)

// The regex read no stop (default) and the LLM read the caller's: the
// readings agree, and a higher stop than the default is sent as move_sl.
func TestLLMStopReplacesDefaultStop(t *testing.T) {
	for _, tc := range []struct {
		llmSL  string
		wantSL int64 // 0 = no move_sl
	}{
		{"185", 18500}, // above the default 181: taken
		{"175", 0},     // below the default: kept
	} {
		const call = "BUY NIFTY PE 22750 ABOVE 191 upside 202 / 221"
		r := &scriptReader{res: func(text, _ string) (LLMResult, error) {
			if text == call {
				return llmCall(22750, "PE", "191", tc.llmSL), nil
			}
			return LLMResult{Kind: "noise", Action: "none", Confidence: "high"}, nil
		}}
		h, s, _ := newPipeline(t, r, true)
		h.defs = Defaults{SLPoints: map[string]int64{"NIFTY": 10}}
		h.r.dispatch(msg(1, call), tNow)
		h.r.waitIdle()
		if len(s.calls) != 1 || !s.calls[0].SLDefault || s.calls[0].SLPaise != 18100 {
			t.Fatalf("LLM SL %s: calls %+v", tc.llmSL, s.calls)
		}
		acts := s.actions()
		if slices.Contains(acts, string(model.TGCancel)) {
			t.Fatalf("LLM SL %s: call cancelled: %v", tc.llmSL, acts)
		}
		var sl int64
		for _, f := range s.follows {
			if f.Action == model.TGMoveSL {
				sl = f.NewSLPaise
			}
		}
		if sl != tc.wantSL {
			t.Fatalf("LLM SL %s: move_sl %d, want %d (follow-ups %v)", tc.llmSL, sl, tc.wantSL, acts)
		}
	}
}

func TestBetterTargetsCapsMisreads(t *testing.T) {
	rx := model.TGSignal{TriggerPaise: 12000, SLPaise: 10500, Targets: []int64{13000}, TargetsDefault: true}
	// risk 15 points, 6R = 210: 140 kept, 1400 and everything after dropped.
	if got := betterTargets(rx, []int64{14000, 140000, 16000}, 6); !slices.Equal(got, []int64{14000}) {
		t.Fatalf("got %v, want [14000]", got)
	}
	if got := betterTargets(rx, []int64{140000}, 6); got != nil {
		t.Fatalf("misread kept: %v", got)
	}
	if got := betterTargets(rx, []int64{14000, 140000}, 0); len(got) != 2 {
		t.Fatalf("no cap: %v", got)
	}
}

func TestCallDiffSkipsDefaultStop(t *testing.T) {
	a := model.TGSignal{Underlying: "NIFTY", Strike: 22750, OptionType: "PE", TriggerPaise: 19100, SLPaise: 18100, SLDefault: true}
	b := a
	b.SLPaise, b.SLDefault = 18500, false
	if d := callDiff(a, b); d != "" {
		t.Fatalf("default stop counted: %q", d)
	}
	a.SLDefault = false
	if d := callDiff(a, b); d == "" {
		t.Fatal("two read stops that differ agree")
	}
}
