package tgsignal

import (
	"errors"
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		und, opt string
		strike   int64
		trig, sl int64
		targets  []int64
	}{
		{"user example", "BUY NIFTY 24500 CE\nABOVE 120\nTARGET 140 / 160\nSL 100",
			"NIFTY", "CE", 24500, 12000, 10000, []int64{14000, 16000}},
		{"one line lower case", "buy nifty 24300 pe above 95.5 tgt 110-130 sl 80",
			"NIFTY", "PE", 24300, 9550, 8000, []int64{11000, 13000}},
		{"emoji and expiry", "🔥 BUY SENSEX 28 OCT 81000 CE 🔥\nNear : 210\nSL: 180\nTarget: 240, 270, 300+",
			"SENSEX", "CE", 81000, 21000, 18000, []int64{24000, 27000, 30000}},
		{"at sign", "NIFTY 24500 CALL BUY @ 120 SL 100 TGT 150",
			"NIFTY", "CE", 24500, 12000, 10000, []int64{15000}},
		{"indian operator live", "F&O | ⚡ INTRADAY\n\n🟢 BUY NIFTY PE 22750\n\n💰 Entry: Near Above 191.00\n🎯 Target:1st: ₹202.00 , 2ND:221 \n🛑 Stop Loss: ₹182.00\n\n\nWait for entry \n\nCandle closing ka wait karna \n\nDisclaimer: Investments in securities markets are subject to market risks.",
			"NIFTY", "PE", 22750, 19100, 18200, []int64{20200, 22100}},
		{"stop loss words", "BUY NIFTY 24500 PUT ABOVE 120 STOP LOSS 100",
			"NIFTY", "PE", 24500, 12000, 10000, nil},
		{"TG keyword", "NIFTY 26200 PUT\nBUY ABOVE 250\nTG 260/290/\nSL 240",
			"NIFTY", "PE", 26200, 25000, 24000, []int64{26000, 29000}},
		{"TG one line", "SENSEX 83700 CALL BUY ABOVE 510 TG 530/570/600 SL 480",
			"SENSEX", "CE", 83700, 51000, 48000, []int64{53000, 57000, 60000}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := Parse(c.text)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if s.Underlying != c.und || s.OptionType != c.opt || s.Strike != c.strike ||
				s.TriggerPaise != c.trig || s.SLPaise != c.sl || !slices.Equal(s.Targets, c.targets) {
				t.Fatalf("got %+v", s)
			}
		})
	}
}

func TestParseNextDay(t *testing.T) {
	// BTST / "for tomorrow" calls are flagged for next-day arming.
	btst := "BTST TRADE FOR TOMORROW\nNIFTY 25600 CALL\nBUY ABOVE 66\nTG 100/150/190\nSL 56"
	s, err := Parse(btst)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !s.ForNextDay {
		t.Fatalf("BTST call: ForNextDay = false, want true")
	}
	// Hindi "kal" (next day) is caught via the lexicon, not a hardcoded
	// English regex.
	s, err = Parse("NIFTY 25600 CE kal ke liye\nBUY ABOVE 66\nSL 56\nTGT 100")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !s.ForNextDay {
		t.Fatalf("kal call: ForNextDay = false, want true")
	}
	// A normal intraday call is not flagged.
	s, err = Parse("BUY NIFTY 24500 CE ABOVE 120 SL 100 TGT 150")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if s.ForNextDay {
		t.Fatalf("intraday call: ForNextDay = true, want false")
	}
}

func TestParseRejects(t *testing.T) {
	notCalls := []string{
		"Good morning traders",
		"TARGET 1 DONE 140 🎯",
		"EXIT NIFTY 24500 CE at 135",
	}
	for _, text := range notCalls {
		if _, err := Parse(text); !errors.Is(err, ErrNotACall) {
			t.Errorf("%q: err %v, want ErrNotACall", text, err)
		}
	}
	bad := []string{
		"BUY NIFTY 24500 CE ABOVE 120 TARGET 140", // no SL
		"BUY NIFTY 24500 CE ABOVE 120 SL 130",     // SL above entry
		"BUY FINNIFTY 26000 CE ABOVE 300 SL 250",  // unsupported
		"BUY NIFTY 24500 CE SL 100",               // no entry
	}
	for _, text := range bad {
		if _, err := Parse(text); err == nil || errors.Is(err, ErrNotACall) {
			t.Errorf("%q: err %v, want a refusal", text, err)
		}
	}
}

func TestToPaise(t *testing.T) {
	for in, want := range map[string]int64{"120": 12000, "120.5": 12050, "0.05": 5, "99.999": 9999} {
		if got := toPaise(in); got != want {
			t.Errorf("toPaise(%q) = %d, want %d", in, got, want)
		}
	}
}

// BANKNIFTY in either spelling is BANKNIFTY, never NIFTY.
func TestParse_BankNifty(t *testing.T) {
	for _, text := range []string{
		"BUY BANKNIFTY 57000 CE ABOVE 420 SL 380 TARGET 460/500",
		"buy bank nifty 57000 ce above 420 sl 380 target 460/500",
		"BUY NIFTY BANK 57000 CE ABOVE 420 SL 380 TARGET 460/500",
	} {
		s, err := Parse(text)
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		if s.Underlying != "BANKNIFTY" || s.Strike != 57000 || s.OptionType != "CE" || s.TriggerPaise != 42000 || s.SLPaise != 38000 {
			t.Fatalf("%q: %+v", text, s)
		}
	}
	if s, err := Parse("BUY NIFTY 26000 CE ABOVE 120 SL 100 TARGET 140"); err != nil || s.Underlying != "NIFTY" {
		t.Fatalf("NIFTY call: %+v %v", s, err)
	}
	if got := (LLMResult{Underlying: "Bank Nifty"}).Call().Underlying; got != "BANKNIFTY" {
		t.Fatalf("LLM underlying = %q", got)
	}
}

// Range calls (channel 1484139581, Dec 7): "Range 175-80" is a buy between
// ₹175 and ₹180; the entry is the low end and the top caps the LIMIT.
func TestParseRange(t *testing.T) {
	cases := []struct {
		name           string
		text           string
		strike         int64
		opt            string
		trig, high, sl int64
		targets        []int64
	}{
		{"shorthand 175-80", "NIFTY 25900 PE 📊\n\nBUY. Range 175-80\n\nSL. 160\n\nTARGET 195+🎯",
			25900, "PE", 17500, 18000, 16000, []int64{19500}},
		{"shorthand 175-78", "NIFTY 25700 CE 📊\n\nBUY. Range 175-78\n\nSL. 160\n\nTARGET 190+🎯",
			25700, "CE", 17500, 17800, 16000, []int64{19000}},
		{"shorthand 130-35", "NIFTY 25750 CE 📊\n\nBUY. Range 130-35\n\nSL. 115\n\nTARGET 145+🎯",
			25750, "CE", 13000, 13500, 11500, []int64{14500}},
		{"abc typo", "NIFTY 25850 PE 📊\n\nBUY. Abc 180\n\nSL. 165\n\nTARGET 195+🎯",
			25850, "PE", 18000, 0, 16500, []int64{19500}},
		{"abv", "BUY NIFTY 25850 PE ABV 180 SL 165 TGT 195",
			25850, "PE", 18000, 0, 16500, []int64{19500}},
		{"entry full range", "BUY NIFTY 25900 PE\nEntry 175-180\nSL 160\nTarget 195",
			25900, "PE", 17500, 18000, 16000, []int64{19500}},
		{"range to", "BUY NIFTY 25900 PE\nRange 175 to 180\nSL 160\nTarget 195",
			25900, "PE", 17500, 18000, 16000, []int64{19500}},
		{"between", "BUY NIFTY 25900 PE BETWEEN 98-102 SL 85 TGT 120",
			25900, "PE", 9800, 10200, 8500, []int64{12000}},
		{"range too wide ignored", "BUY NIFTY 25900 PE\nRange 175-260\nSL 160\nTarget 300",
			25900, "PE", 17500, 0, 16000, []int64{30000}},
		{"no range above", "BUY NIFTY 24500 CE\nABOVE 120\nTARGET 140 / 160\nSL 100",
			24500, "CE", 12000, 0, 10000, []int64{14000, 16000}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := Parse(c.text)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if s.Strike != c.strike || s.OptionType != c.opt || s.TriggerPaise != c.trig ||
				s.EntryHighPaise != c.high || s.SLPaise != c.sl || !slices.Equal(s.Targets, c.targets) {
				t.Fatalf("got %+v", s)
			}
		})
	}
}

func TestRangeHigh(t *testing.T) {
	cases := []struct {
		low  int64
		hi   string
		want int64
	}{
		{17500, "80", 18000}, {17500, "78", 17800}, {13000, "35", 13500},
		{17500, "180", 18000}, {9800, "102", 10200}, {9500, "9", 9900},
		{17500, "175", 0}, {17500, "260", 0}, {17550, "80.5", 18050},
	}
	for _, c := range cases {
		if got := rangeHigh(c.low, c.hi); got != c.want {
			t.Errorf("rangeHigh(%d, %q) = %d, want %d", c.low, c.hi, got, c.want)
		}
	}
}

// An edit that reads a different range top changes the call; an edit
// read without one (the LLM's reading) does not.
func TestSameCallRange(t *testing.T) {
	old, err := Parse("NIFTY 25900 PE\nBUY. Range 175-80\nSL. 160\nTARGET 195")
	if err != nil {
		t.Fatal(err)
	}
	edit := old
	if !sameCall(old, edit) {
		t.Fatal("same range read as a change")
	}
	edit.EntryHighPaise = 0
	if !sameCall(old, edit) {
		t.Fatal("edit without a range top read as a change")
	}
	edit.EntryHighPaise = 17800
	if sameCall(old, edit) {
		t.Fatal("new range top read as the same call")
	}
}

// TRADING PATHSALA, Dec 9 #140663: "Watch Above" is a call; the hidden
// VIP levels leave the stop to the defaults (ErrNoSL).
func TestParseWatchAboveVIP(t *testing.T) {
	sig, err := Parse("SENSEX 84400 CE\n\nWatch Above 390\n\nTGT VIP\n\nSL VIP")
	if !errors.Is(err, ErrNoSL) {
		t.Fatalf("err %v, want ErrNoSL", err)
	}
	if sig.Underlying != "SENSEX" || sig.Strike != 84400 || sig.OptionType != "CE" || sig.TriggerPaise != 39000 || len(sig.Targets) != 0 {
		t.Fatalf("sig %+v", sig)
	}
	sig, err = Parse("SENSEX 84400 CE Watch Above 390 SL 360 TGT 420")
	if err != nil || sig.SLPaise != 36000 || len(sig.Targets) != 1 || sig.Targets[0] != 42000 {
		t.Fatalf("full watch call %+v %v", sig, err)
	}
	for _, text := range []string{"Watch this level", "Watch SENSEX 84400 CE", "SENSEX 84400 CE watch 390"} {
		if _, err := Parse(text); !errors.Is(err, ErrNotACall) {
			t.Errorf("%q: err %v, want ErrNotACall", text, err)
		}
	}
}
