package tgsignal

import (
	"testing"

	"trading-systemv1/internal/model"
)

var prodDefaults = Defaults{
	SLPoints:     map[string]int64{"NIFTY": 10, "SENSEX": 30, "BANKNIFTY": 30},
	SLPct:        10,
	TargetPoints: map[string][]int64{"NIFTY": {10}, "SENSEX": {20}, "BANKNIFTY": {20}},
}

func TestDefaultSLPointsPerIndex(t *testing.T) {
	for _, tc := range []struct {
		under string
		want  int64
	}{{"SENSEX", 45000 - 3000}, {"NIFTY", 45000 - 1000}, {"BANKNIFTY", 45000 - 3000}, {"FINNIFTY", 45000 * 90 / 100}} {
		rx := model.TGSignal{Underlying: tc.under, Strike: 84100, OptionType: "PE", TriggerPaise: 45000}
		got, err := withDefaultSL(rx, ErrNoSL, prodDefaults)
		if err != nil || got.SLPaise != tc.want || !got.SLDefault {
			t.Errorf("%s: sl %d (%v), want %d", tc.under, got.SLPaise, err, tc.want)
		}
	}
	// A small premium (trigger at or below the points) gets half the
	// entry: #247333, SENSEX above 13 with "SL paid".
	rx := model.TGSignal{Underlying: "SENSEX", Strike: 83600, OptionType: "CE", TriggerPaise: 1300}
	if got, err := withDefaultSL(rx, ErrNoSL, prodDefaults); err != nil || got.SLPaise != 650 || !got.SLDefault {
		t.Errorf("small premium: %+v %v", got, err)
	}
	// LLM reading, same rule.
	r := llmWithDefaultSL(LLMResult{Kind: "new_call", Underlying: "Sensex", Strike: 84100, OptionType: "PE", Trigger: "450"}, prodDefaults)
	if c := r.Call(); c.SLPaise != 42000 || !c.SLDefault {
		t.Errorf("llm sl %+v", c)
	}
}

// Default stop and target are option premium points per underlying:
// NIFTY -10/+10, SENSEX and BANKNIFTY -30/+20.
func TestDefaultTargets(t *testing.T) {
	for _, tc := range []struct {
		under          string
		trigger        int64
		wantSL, wantT1 int64
	}{{"NIFTY", 12800, 11800, 13800}, {"SENSEX", 51000, 48000, 53000}, {"BANKNIFTY", 30000, 27000, 32000}} {
		rx := model.TGSignal{Underlying: tc.under, Strike: 25800, OptionType: "CE", TriggerPaise: tc.trigger}
		c, err := withDefaultSL(rx, ErrNoSL, prodDefaults)
		c = withDefaultTargets(c, prodDefaults)
		if err != nil || c.SLPaise != tc.wantSL || len(c.Targets) != 1 || c.Targets[0] != tc.wantT1 || !c.TargetsDefault {
			t.Errorf("%s: sl %d targets %v (%v), want sl %d target %d", tc.under, c.SLPaise, c.Targets, err, tc.wantSL, tc.wantT1)
		}
	}
	// No entry for the underlying: "*" applies, else none.
	star := Defaults{TargetPoints: map[string][]int64{"*": {20, 30}}}
	if c := withDefaultTargets(model.TGSignal{Underlying: "FINNIFTY", TriggerPaise: 45000}, star); len(c.Targets) != 2 || c.Targets[1] != 48000 {
		t.Fatalf("* targets %+v", c)
	}
	if c := withDefaultTargets(model.TGSignal{Underlying: "FINNIFTY", TriggerPaise: 45000}, prodDefaults); len(c.Targets) != 0 {
		t.Fatalf("targets for an unlisted underlying %+v", c)
	}
	own := withDefaultTargets(model.TGSignal{Underlying: "NIFTY", TriggerPaise: 45000, Targets: []int64{48000}}, prodDefaults)
	if len(own.Targets) != 1 || own.Targets[0] != 48000 || own.TargetsDefault {
		t.Fatalf("caller targets replaced %+v", own)
	}
	if off := withDefaultTargets(model.TGSignal{Underlying: "NIFTY", TriggerPaise: 45000}, Defaults{}); len(off.Targets) != 0 {
		t.Fatalf("targets with defaults off %+v", off)
	}
}

func TestParseDefaultPoints(t *testing.T) {
	m, err := parseSLPoints("nifty=15, SENSEX=30")
	if err != nil || m["NIFTY"] != 15 || m["SENSEX"] != 30 {
		t.Fatalf("%v %v", m, err)
	}
	for _, bad := range []string{"NIFTY", "NIFTY=0", "=5", "NIFTY=x"} {
		if _, err := parseSLPoints(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if m, err := parseSLPoints("off"); err != nil || len(m) != 0 {
		t.Errorf("off: %v %v", m, err)
	}
	p, err := parseTargetPoints("20,30")
	if err != nil || len(p["*"]) != 2 || p["*"][1] != 30 {
		t.Fatalf("old form: %v %v", p, err)
	}
	p, err = parseTargetPoints("nifty=10, SENSEX=20,BANKNIFTY=20/30")
	if err != nil || len(p["NIFTY"]) != 1 || p["NIFTY"][0] != 10 || p["SENSEX"][0] != 20 || len(p["BANKNIFTY"]) != 2 {
		t.Fatalf("per index: %v %v", p, err)
	}
	if p, err := parseTargetPoints("off"); err != nil || len(p) != 0 {
		t.Errorf("off: %v %v", p, err)
	}
	for _, bad := range []string{"30,20", "0", "x", "20,20", "NIFTY=", "NIFTY=20/10", "NIFTY=-5", "=10", "NIFTY=10,20"} {
		if _, err := parseTargetPoints(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The "SL paid" SENSEX call from the dashboard: SL 420, target 470.
func TestSensexSLPaidCallGetsPointDefaults(t *testing.T) {
	h, s, _ := newTestHandler(t, nil)
	h.defs = prodDefaults
	h.chats.set(append(h.chats.ids(), 42))
	h.onMessage(t.Context(), msg(1, "💠SENSEX 26 NOV 84100 PE💠\n\n↗️ BUY ABOVE :- 450 🔺\n\nStoploss : PAID"), tNow)
	if len(s.calls) != 1 {
		t.Fatalf("calls %+v", s.calls)
	}
	c := s.calls[0]
	if c.SLPaise != 42000 || !c.SLDefault || len(c.Targets) != 1 || c.Targets[0] != 47000 || !c.TargetsDefault {
		t.Fatalf("call %+v", c)
	}
}

// Small premium: stop entry/2, one target entry×1.5; the points apply
// above it, and caller levels are never changed.
func TestSmallPremiumDefaults(t *testing.T) {
	for _, tc := range []struct {
		under   string
		trigger int64
		sl      int64
		targets []int64
	}{
		{"SENSEX", 1300, 650, []int64{1950}},
		{"NIFTY", 800, 400, []int64{1200}},
		{"SENSEX", 3000, 1500, []int64{4500}},    // the points: small
		{"SENSEX", 45000, 42000, []int64{47000}}, // normal premium: points
		{"NIFTY", 1100, 550, []int64{1650}},      // just above the points: still small
		{"NIFTY", 2000, 1000, []int64{3000}},     // twice the points: both rules agree
		{"NIFTY", 2500, 1500, []int64{3500}},     // above twice: points
	} {
		if got := prodDefaults.stopFor(tc.under, tc.trigger); got != tc.sl {
			t.Errorf("%s %d: stop %d, want %d", tc.under, tc.trigger, got, tc.sl)
		}
		c := withDefaultTargets(model.TGSignal{Underlying: tc.under, TriggerPaise: tc.trigger}, prodDefaults)
		if !c.TargetsDefault || len(c.Targets) != len(tc.targets) || c.Targets[0] != tc.targets[0] {
			t.Errorf("%s %d: targets %v, want %v", tc.under, tc.trigger, c.Targets, tc.targets)
		}
	}
	c := withDefaultTargets(model.TGSignal{Underlying: "SENSEX", TriggerPaise: 1300, Targets: []int64{2500}}, prodDefaults)
	if c.TargetsDefault || c.Targets[0] != 2500 {
		t.Errorf("caller target changed: %+v", c)
	}
	// The LLM's reading of #247333 is a valid call.
	r := llmWithDefaultSL(LLMResult{Kind: "new_call", Underlying: "SENSEX", Strike: 83600, OptionType: "CE", Trigger: "13"}, prodDefaults)
	if call := withDefaultTargets(r.Call(), prodDefaults); call.Validate() != nil || call.SLPaise != 650 || call.Targets[0] != 1950 {
		t.Errorf("llm call %+v: %v", call, call.Validate())
	}
}

// TRADING PATHSALA #140663: a "Watch Above" call with VIP levels is sent
// with the default stop and targets, not refused.
func TestWatchAboveVIPCallGetsDefaults(t *testing.T) {
	h, s, _ := newTestHandler(t, nil)
	h.defs = prodDefaults
	h.chats.set(append(h.chats.ids(), 42))
	h.onMessage(t.Context(), msg(1, "SENSEX 84400 CE\n\nWatch Above 390\n\nTGT VIP\n\nSL VIP"), tNow)
	if len(s.calls) != 1 {
		t.Fatalf("calls %+v", s.calls)
	}
	c := s.calls[0]
	if c.TriggerPaise != 39000 || c.SLPaise != 36000 || !c.SLDefault || !c.TargetsDefault || len(c.Targets) == 0 {
		t.Fatalf("call %+v", c)
	}
}
