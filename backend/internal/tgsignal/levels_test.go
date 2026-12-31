package tgsignal

import (
	"database/sql"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

const paidCall = "NIFTY 25900 CE\nWATCH ABOVE 220\nTGT VIP\nSL VIP"

func TestLocalLevels(t *testing.T) {
	for _, c := range []struct {
		text string
		sl   int64
		tgt  []int64
	}{
		{"SL 190", 19000, nil},
		{"Stoploss : 190.5", 19050, nil},
		{"SL 20 points", 20000, nil},
		{"TGT 240/260", 0, []int64{24000, 26000}},
		{"Target 1: 240\nTarget 2: 260", 0, []int64{24000, 26000}},
		{"SL 190 TGT 240/260", 19000, []int64{24000, 26000}},
		{"TGT 240, 260\nSL 190", 19000, []int64{24000, 26000}},
		{"New SL 190 🔥", 19000, nil},
		{"SL 230", 0, nil},         // not below the entry
		{"SL 190 TGT 200", 0, nil}, // one level is wrong: not guessed
		{"SL VIP", 0, nil},
		{"SL hit 190", 0, nil},
		{"Target 240 done", 0, nil},
		{"Target 240 ✅", 0, nil},
		{"SL 190?", 0, nil},
		{"SL mat lagao 190", 0, nil},
		{"190", 0, nil},
		{"NIFTY 26000 PE SL 190", 0, nil},
	} {
		sl, tgt := localLevels(c.text, 22000)
		if sl != c.sl || !slices.Equal(tgt, c.tgt) {
			t.Errorf("%q: %d %v", c.text, sl, tgt)
		}
	}
}

func levelsPipeline(t *testing.T, needSL, needTarget bool, calls ...string) (*handler, *safeSink) {
	t.Helper()
	h, s, _ := newPipeline(t, nil, true)
	h.defs = prodDefaults
	h.chats.setNeeds(ids(needSL), ids(needTarget))
	for i, c := range calls {
		h.r.dispatch(msg(i+1, c), tNow)
	}
	h.r.waitIdle()
	return h, s
}

func ids(on bool) []int64 {
	if on {
		return []int64{42}
	}
	return nil
}

func TestLateLevelsSent(t *testing.T) {
	for _, reply := range []int{0, 1} {
		h, s := levelsPipeline(t, true, true, paidCall)
		if len(s.calls) != 1 || !s.calls[0].SLDefault || !s.calls[0].TargetsDefault {
			t.Fatalf("call %+v", s.calls)
		}
		m := msg(2, "SL 190 TGT 240/260")
		m.ReplyTo = reply
		h.r.dispatch(m, tNow)
		h.r.waitIdle()
		if got := s.actions(); !slices.Equal(got, []string{"set_targets", "move_sl"}) {
			t.Fatalf("reply %d: %v", reply, got)
		}
		if f := s.follows; f[0].ReplyToMsgID != 1 || f[1].NewSLPaise != 19000 || len(f[0].Targets) != 2 {
			t.Fatalf("follow-ups %+v", f)
		}
	}
	// Only the target needed: the needed level goes last, so the trade
	// starts with both.
	h, s := levelsPipeline(t, false, true, paidCall)
	h.r.dispatch(msg(2, "SL 200 TGT 240/260"), tNow)
	h.r.waitIdle()
	if got := s.actions(); !slices.Equal(got, []string{"move_sl", "set_targets"}) {
		t.Fatalf("needs target: %v", got)
	}
}

func TestLateLevelsNotSent(t *testing.T) {
	other := strings.Replace(paidCall, "25900 CE", "25800 PE", 1)
	h, s := levelsPipeline(t, true, true, paidCall, other)
	h.r.dispatch(msg(3, "SL 190 TGT 240/260"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 0 {
		t.Fatalf("two open calls: %v", got)
	}
	// Switches off: unreplied levels are read as before.
	h, s = levelsPipeline(t, false, false, paidCall)
	h.r.dispatch(msg(2, "SL 190 TGT 240/260"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 0 {
		t.Fatalf("switches off: %v", got)
	}
	// A bought call keeps its levels.
	h, s = levelsPipeline(t, true, true, paidCall)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.r.dispatch(msg(2, "SL 190 TGT 240/260"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 0 {
		t.Fatalf("held: %v", got)
	}
}

// An edit that only fills in the hidden levels changes the call there.
func TestEditAddsLevels(t *testing.T) {
	for _, need := range []bool{true, false} {
		h, s := levelsPipeline(t, need, need, paidCall)
		m := msg(1, "NIFTY 25900 CE\nWATCH ABOVE 220\nTGT 240/260\nSL 190")
		m.Edited = true
		h.r.dispatch(m, tNow)
		h.r.waitIdle()
		if n, _ := s.counts(); (n == 2) != need {
			t.Fatalf("need %v: %d calls", need, n)
		}
	}
}

// The LLM's stop below our default counts only where a stop is needed.
func TestLLMStopBelowDefault(t *testing.T) {
	read := func(string, string) (LLMResult, error) {
		r := llmCall(25900, "CE", "220", "195")
		r.Targets = []string{"240"}
		return r, nil
	}
	for _, onPrice := range []bool{false, true} {
		for _, need := range []bool{true, false} {
			h, s, _ := newPipeline(t, &scriptReader{res: read}, true)
			h.defs = prodDefaults
			h.chats.setNeeds(ids(need), nil)
			if onPrice {
				h.chats.setPrice([]int64{42})
			}
			h.r.dispatch(msg(1, paidCall), tNow)
			h.r.waitIdle()
			got := s.calls[0].SLPaise == 19500 && !s.calls[0].SLDefault
			for _, f := range s.follows {
				got = got || (f.Action == model.TGMoveSL && f.NewSLPaise == 19500)
			}
			if got != need {
				t.Errorf("on price %v, need %v: calls %+v follows %+v", onPrice, need, s.calls, s.follows)
			}
		}
	}
}

// The new events are notes: they change no state.
func TestLevelEventsAreNotes(t *testing.T) {
	h, _ := levelsPipeline(t, true, false, paidCall)
	tc := h.ctxs.byCall(42, 1)
	h.ctxs.outcome("42:1", TGEventArmed, tNow)
	for _, e := range []string{TGEventLevelsMissing, TGEventLevelsReady} {
		h.ctxs.outcome("42:1", e, tNow.Add(time.Second))
		if tc.state != TGEventArmed || tc.closed || tc.held {
			t.Fatalf("%s changed the call: %q", e, tc.state)
		}
	}
}

// Every December call that hides its levels is on our defaults, and a call
// that gives them is not. Needs the extracted journals.
func TestDecemberHiddenLevels(t *testing.T) {
	dbs, _ := filepath.Glob("../../data/extract/*/tgsignal-*.db")
	if len(dbs) == 0 {
		t.Skip("no extracted journals")
	}
	hidden, given := 0, 0
	for _, p := range dbs {
		for _, txt := range sentCallTexts(t, p) {
			rx, err := Parse(txt)
			if err != nil && err != ErrNoSL {
				continue
			}
			rx, err = withDefaultSL(rx, err, prodDefaults)
			if err != nil {
				continue
			}
			rx = withDefaultTargets(rx, prodDefaults)
			sl, tgt := hides(txt, reSL.String()), hides(txt, reTarget.String())
			if sl != rx.SLDefault && (sl || hasPriceAfter(txt, reSL.String())) {
				t.Errorf("stop hidden %v, default %v: %q", sl, rx.SLDefault, clip(txt, 120))
			}
			if tgt != rx.TargetsDefault && (tgt || hasPriceAfter(txt, reTarget.String())) {
				t.Errorf("target hidden %v, default %v: %q", tgt, rx.TargetsDefault, clip(txt, 120))
			}
			if sl || tgt {
				hidden++
			} else {
				given++
			}
		}
	}
	t.Logf("%d calls hide a level, %d do not", hidden, given)
	if hidden == 0 || given == 0 {
		t.Fatal("no examples")
	}
}

func sentCallTexts(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT DISTINCT text FROM messages WHERE verdict = 'SENT'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func hides(text, key string) bool {
	return regexp.MustCompile(key + `[^\pL\d\n]*(?:VIP|PAID)\b`).MatchString(strings.ToUpper(text))
}

func hasPriceAfter(text, key string) bool {
	return regexp.MustCompile(key + `[^\pL\d\n]*\d{2,}`).MatchString(strings.ToUpper(text))
}
