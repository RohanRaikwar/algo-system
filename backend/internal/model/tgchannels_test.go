package model

import "testing"

func TestTGStrategyNameFor(t *testing.T) {
	cases := map[string]string{
		"TRADER HIMANSHU":         "TG_TRADER_HIMANSHU",
		"Stock ideas by TCI 🚀":    "TG_STOCK_IDEAS_BY_TCI",
		"  --- ":                  "TG_42",
		"Indian-Operator (Live)!": "TG_INDIAN_OPERATOR_LIVE",
	}
	for in, want := range cases {
		if got := TGStrategyNameFor(in, 42); got != want {
			t.Errorf("TGStrategyNameFor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidateTGChannels(t *testing.T) {
	got, err := ValidateTGChannels([]TGChannel{{ChatID: 2304028783, Title: "TRADER HIMANSHU", WaitActive: true}, {ChatID: 7, Strategy: "tg_tci"}})
	if err != nil || got[0].Strategy != "TG_TRADER_HIMANSHU" || got[1].Strategy != "TG_TCI" || !got[0].WaitActive {
		t.Fatalf("got %+v %v", got, err)
	}
	bad := [][]TGChannel{
		{{ChatID: 0, Strategy: "TG_A"}},
		{{ChatID: 1, Strategy: "TG_A"}, {ChatID: 1, Strategy: "TG_B"}},
		{{ChatID: 1, Strategy: "TG_A"}, {ChatID: 2, Strategy: "TG_A"}},
		{{ChatID: 1, Strategy: "NIFTY50_SR"}},
		{{ChatID: 1, Strategy: "TG_a b"}},
	}
	for i, l := range bad {
		if _, err := ValidateTGChannels(l); err == nil {
			t.Errorf("case %d accepted: %+v", i, l)
		}
	}
}

func TestValidateTGChannelsBuyOnPriceAndCap(t *testing.T) {
	got, err := ValidateTGChannels([]TGChannel{{ChatID: 1229490141, Title: "Nifty call", WaitActive: true, BuyOnPrice: true, EntryCapPaise: 1000}})
	if err != nil || got[0].WaitActive || !got[0].BuyOnPrice || got[0].EntryCapPaise != 1000 {
		t.Fatalf("%+v %v", got, err)
	}
	for _, capP := range []int64{-1, MaxTGChannelEntryCapPaise + 1} {
		if _, err := ValidateTGChannels([]TGChannel{{ChatID: 7, EntryCapPaise: capP}}); err == nil {
			t.Errorf("cap %d accepted", capP)
		}
	}
}
