package tgsignal

import (
	"context"
	"errors"
	"strings"
	"testing"
)

var errTestLLM = errors.New("HTTP 400: bad request")

const call22800 = "🟢 BUY NIFTY PE 22800\n\n💰 Entry: Near Above 191.00\n🎯 Target:1st: ₹202.00 , 2ND:221 \n🛑 Stop Loss: ₹182.00"

// ambiguousSetup: chat 42 with two open calls, #1 waiting and #2 bought;
// notes and alerts are captured.
func ambiguousSetup(t *testing.T, r CallReader) (*handler, *sink, *Journal, map[string][]string, *[]string) {
	t.Helper()
	h, s, j := newTestHandler(t, r)
	notes := map[string][]string{}
	var alerts []string
	h.note = func(key, line string) { notes[key] = append(notes[key], line) }
	h.alert = func(msg string) { alerts = append(alerts, msg) }
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	if fr, ok := r.(*fakeReader); ok {
		fr.res = llmCall(22800, "PE", "191", "182")
	}
	h.onMessage(context.Background(), msg(2, call22800), tNow)
	h.ctxs.outcome("42:2", TGEventEntered, tNow)
	return h, s, j, notes, &alerts
}

func journalVerdict(t *testing.T, j *Journal, id int) string {
	t.Helper()
	rows, err := j.LexRows(tNow.AddDate(0, 0, -1), 42)
	if err != nil {
		t.Fatal(err)
	}
	v := ""
	for _, r := range rows {
		if r.MsgID == id {
			v = r.Verdict
		}
	}
	return v
}

// An unreplied exit that fits several open calls and is not acted on is
// reported: AMBIGUOUS_EXIT in the journal, a note on every open call's
// timeline and one operator alert. Without an LLM it is never acted on.
func TestAmbiguousExitNoLLM(t *testing.T) {
	h, s, j, notes, alerts := ambiguousSetup(t, nil)
	h.onMessage(context.Background(), msg(3, "Sl Hit 🎯"), tNow)
	if len(s.follows) != 0 {
		t.Fatalf("acted: %+v", s.follows)
	}
	if v := journalVerdict(t, j, 3); v != VerdictAmbiguousExit {
		t.Fatalf("verdict %q", v)
	}
	for _, k := range []string{"42:1", "42:2"} {
		if len(notes[k]) != 1 || !strings.Contains(notes[k][0], "AMBIGUOUS_EXIT") || !strings.Contains(notes[k][0], `"Sl Hit 🎯"`) {
			t.Fatalf("notes %s: %v", k, notes[k])
		}
	}
	if len(*alerts) != 1 || !strings.Contains((*alerts)[0], "2 open calls (1, 2)") {
		t.Fatalf("alerts %v", *alerts)
	}
}

// The LLM says the exit is not about the latest call: reported the same.
func TestAmbiguousExitLLMNotAbout(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, j, _, alerts := ambiguousSetup(t, r)
	r.res = LLMResult{Kind: "follow_up", Action: "exit", Confidence: "high", AboutCall: false, Reason: "which call?"}
	h.onMessage(context.Background(), msg(3, "Exit"), tNow)
	if len(s.follows) != 0 || journalVerdict(t, j, 3) != VerdictAmbiguousExit || len(*alerts) != 1 {
		t.Fatalf("follows %+v verdict %q alerts %v", s.follows, journalVerdict(t, j, 3), *alerts)
	}
}

// The LLM fails on the exit: reported the same.
func TestAmbiguousExitLLMError(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, j, _, alerts := ambiguousSetup(t, r)
	r.err = errTestLLM
	h.onMessage(context.Background(), msg(3, "niklo bhai"), tNow)
	if len(s.follows) != 0 || journalVerdict(t, j, 3) != VerdictAmbiguousExit || len(*alerts) != 1 {
		t.Fatalf("follows %+v verdict %q alerts %v", s.follows, journalVerdict(t, j, 3), *alerts)
	}
}

// Chat that is no exit stays quiet: no alert.
func TestAmbiguousChatNoAlert(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, _, j, _, alerts := ambiguousSetup(t, r)
	r.res = LLMResult{Kind: "noise", Action: "none", Confidence: "high", AboutCall: false, Reason: "chat"}
	h.onMessage(context.Background(), msg(3, "market strong hai bhai"), tNow)
	if len(*alerts) != 0 || journalVerdict(t, j, 3) == VerdictAmbiguousExit {
		t.Fatalf("alerts %v verdict %q", *alerts, journalVerdict(t, j, 3))
	}
}

// A negated exit ("exit mat karo") is no exit: no alert.
func TestAmbiguousNegatedExitNoAlert(t *testing.T) {
	h, _, _, _, alerts := ambiguousSetup(t, nil)
	h.onMessage(context.Background(), msg(3, "exit mat karo"), tNow)
	if len(*alerts) != 0 {
		t.Fatalf("alerts %v", *alerts)
	}
}
