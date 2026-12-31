package tgsignal

import (
	"context"
	"testing"

	"trading-systemv1/internal/model"
)

const actSafeBook = "safe_book"

func safeBookActions(t *testing.T, text string, res LLMResult) []string {
	t.Helper()
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	r.res = func(string, string) (LLMResult, error) { return res, nil }
	h.r.dispatch(msg(2, text), tNow)
	h.r.waitIdle()
	return s.actions()
}

var llmNoise = LLMResult{Kind: "noise", Action: "none", Confidence: "high", AboutCall: true, Reason: "chat"}

// The caller's advice to book is read locally, without a reply, on the
// chat's only open call.
func TestSafeBookLocal(t *testing.T) {
	for _, txt := range []string{
		"Safe trade book small profit, and safe day", // Dec 31 TRADEVIX
		"Safe trader can book",
		"SAFE TRADER CAN BOOK SMALL PROFIT",
		"Safe traders exit 🙏",
		"Safe trader exit kar sakte h",
		"Book small profit ✅",
		"small profit book kar lo",
	} {
		if got := safeBookActions(t, txt, llmNoise); len(got) != 1 || got[0] != actSafeBook {
			t.Errorf("%q: %v", txt, got)
		}
	}
}

// Results, partial booking, questions and negations are no such advice.
func TestSafeBookNotRead(t *testing.T) {
	for _, txt := range []string{
		"Small profit booked 120",
		"Safe traders booked profit",
		"Half book",
		"50% book",
		"Kuchh profit book kar lena",
		"Safe trader can book?",
		"Safe traders don't book",
		"Safe trader exit mat karo",
		"Safe trader buy SENSEX 81800 PE and book small profit",
		"Safe traders wait",
		"Sl ctc kar lena, safe traders exit",
	} {
		if got := safeBookActions(t, txt, llmNoise); len(got) != 0 {
			t.Errorf("%q acted: %v", txt, got)
		}
	}
}

// Clear exits stay exits.
func TestSafeBookPlainExitUnchanged(t *testing.T) {
	for _, txt := range []string{"Exit", "Book profit", "profit book kar lo"} {
		if got := safeBookActions(t, txt, llmNoise); len(got) != 1 || got[0] != string(model.TGExit) {
			t.Errorf("%q: %v", txt, got)
		}
	}
}

// Another wording is read by the LLM.
func TestSafeBookFromLLM(t *testing.T) {
	res := LLMResult{Kind: "follow_up", Action: actSafeBook, Confidence: "high", AboutCall: true, Reason: "advice to book"}
	if err := res.valid(); err != nil {
		t.Fatalf("safe_book is not a valid action: %v", err)
	}
	if got := safeBookActions(t, "jo log safe rehna chahte wo profit le lijiye", res); len(got) != 1 || got[0] != actSafeBook {
		t.Fatalf("follow-ups %v", got)
	}
}

// Several open calls and nothing picks one: never acted on, reported once,
// also when the LLM says it is about the latest call.
func TestSafeBookGuessReported(t *testing.T) {
	about := LLMResult{Kind: "follow_up", Action: actSafeBook, Confidence: "high", AboutCall: true, Reason: "advice"}
	for _, txt := range []string{"Safe trade book small profit, and safe day", "jo log safe rehna chahte wo profit le lijiye"} {
		r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
		h, s, j, _, alerts := ambiguousSetup(t, r)
		r.res = about
		h.onMessage(context.Background(), msg(3, txt), tNow)
		if len(s.follows) != 0 || journalVerdict(t, j, 3) != VerdictAmbiguousExit || len(*alerts) != 1 {
			t.Fatalf("%q: follows %+v verdict %q alerts %v", txt, s.follows, journalVerdict(t, j, 3), *alerts)
		}
	}
}

// BOOK_SKIPPED is a note: the call stays held.
func TestBookSkippedIsNoState(t *testing.T) {
	h, _, _ := newPipeline(t, &scriptReader{res: agreeing}, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.ctxs.outcome("42:1", TGEventFilled, tNow)
	h.ctxs.outcome("42:1", "BOOK_SKIPPED", tNow)
	tc, _ := h.ctxs.link(reply(3, 1, ""), tNow)
	if tc == nil || !h.ctxs.isHeld(tc) || tc.state != TGEventFilled {
		t.Fatalf("state %+v", tc)
	}
}

// An edit of an acted-on "safe trader can book" is noticed.
func TestSafeBookReadAction(t *testing.T) {
	if got := readAction("safe_book (local)"); got != actSafeBook {
		t.Fatalf("read action %q", got)
	}
}
