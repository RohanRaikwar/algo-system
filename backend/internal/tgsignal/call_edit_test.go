package tgsignal

import (
	"errors"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// vyomCall is a call only the LLM reads (#247172): no stop or targets.
const vyomCall = "SENSEX 03 DEC  83600  PE\n\nBuy above 385\n\nTARGET: paid\nSL: paid\n\nFor risk, disclosures, and disclaimers, mitc, investor charter, and others.\nPlease visit our website: https://vyomresearch.in"

// The test config has no default stop, so the reading gives one (the
// live run sets entry − 30 for SENSEX).
func vyomReading(trigger string) LLMResult {
	sl := map[string]string{"385": "355", "402": "372"}[trigger]
	return LLMResult{Kind: "new_call", Underlying: "SENSEX", Strike: 83600, OptionType: "PE", Trigger: trigger, SL: sl,
		Action: "none", Confidence: "high", Reason: "call, paid levels"}
}

// editScript reads vyomCall as the call and each edit as edits says.
func editScript(edits map[string]func() (LLMResult, error)) *scriptReader {
	return &scriptReader{res: func(text, _ string) (LLMResult, error) {
		if strings.TrimSpace(text) == strings.TrimSpace(vyomCall) {
			return vyomReading("385"), nil
		}
		if f, ok := edits[text]; ok {
			return f()
		}
		return LLMResult{Kind: "noise", Action: "none", Confidence: "high", Reason: "chat"}, nil
	}}
}

func armVyom(t *testing.T, r *scriptReader) (*handler, *safeSink, *[]string) {
	t.Helper()
	h, s, _ := newPipeline(t, r, true)
	var notes []string
	h.note = func(_, line string) { notes = append(notes, line) }
	h.r.dispatch(msg(1, vyomCall), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 {
		t.Fatalf("call not armed: %d", c)
	}
	return h, s, &notes
}

// #247172: an edit with the same call 2 s later (a link preview) changes
// nothing; before, it cancelled the call.
func TestCallEditSameCallKeeps(t *testing.T) {
	r := editScript(nil)
	h, s, _ := armVyom(t, r)
	h.r.dispatch(edited(1, vyomCall+" "), tNow)
	h.r.waitIdle()
	if c, f := s.counts(); c != 1 || f != 0 {
		t.Fatalf("calls %d follow-ups %v", c, s.actions())
	}
	if h.ctxs.isClosed(h.ctxs.byCall(42, 1)) {
		t.Fatal("call closed")
	}
}

// Not bought, the edit moves the entry: the call is re-published as an
// edit with the new entry.
func TestCallEditNewEntryRepublishes(t *testing.T) {
	text := strings.Replace(vyomCall, "385", "402", 1)
	r := editScript(map[string]func() (LLMResult, error){text: func() (LLMResult, error) { return vyomReading("402"), nil }})
	h, s, _ := armVyom(t, r)
	h.r.dispatch(edited(1, text), tNow)
	h.r.waitIdle()
	if c, f := s.counts(); c != 2 || f != 0 {
		t.Fatalf("calls %d follow-ups %v", c, s.actions())
	}
	if c := s.calls[1]; !c.Edited || c.MsgID != 1 || c.TriggerPaise != 40200 {
		t.Fatalf("edit %+v", c)
	}
}

// Not bought, the edit says cancel: cancelled. An edit into chat (no call,
// no follow-up) withdraws it too.
func TestCallEditCancelOrGone(t *testing.T) {
	for _, text := range []string{"❌ avoid this call", "Good morning everyone"} {
		r := editScript(map[string]func() (LLMResult, error){
			"❌ avoid this call": func() (LLMResult, error) {
				return LLMResult{Kind: "follow_up", Action: "cancel", Confidence: "high", AboutCall: true}, nil
			},
		})
		h, s, _ := armVyom(t, r)
		h.r.dispatch(edited(1, text), tNow)
		h.r.waitIdle()
		if got := s.actions(); len(got) != 1 || got[0] != string(model.TGCancel) {
			t.Fatalf("%q: follow-ups %v", text, got)
		}
	}
}

// An edit the LLM cannot read keeps the call.
func TestCallEditUnreadKeeps(t *testing.T) {
	text := vyomCall + "\nUpdated"
	r := editScript(map[string]func() (LLMResult, error){text: func() (LLMResult, error) { return LLMResult{}, errors.New("HTTP 503") }})
	h, s, notes := armVyom(t, r)
	h.r.dispatch(edited(1, text), tNow)
	h.r.waitIdle()
	if c, f := s.counts(); c != 1 || f != 0 {
		t.Fatalf("calls %d follow-ups %v", c, s.actions())
	}
	if !strings.Contains(strings.Join(*notes, "|"), "CALL_EDIT_UNREAD") {
		t.Fatalf("notes %v", *notes)
	}
}

// #247264: in the trade, an edit never changes or closes it unless it
// says exit or cancel.
func TestCallEditInTrade(t *testing.T) {
	text := strings.Replace(vyomCall, "385", "402", 1)
	r := editScript(map[string]func() (LLMResult, error){
		text: func() (LLMResult, error) { return vyomReading("402"), nil },
		"Exit this call": func() (LLMResult, error) {
			return LLMResult{Kind: "follow_up", Action: "exit", Confidence: "high"}, nil
		},
	})
	h, s, notes := armVyom(t, r)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	for _, e := range []string{vyomCall + " ", text} {
		h.r.dispatch(edited(1, e), tNow)
		h.r.waitIdle()
	}
	if c, f := s.counts(); c != 1 || f != 0 {
		t.Fatalf("calls %d follow-ups %v", c, s.actions())
	}
	if !strings.Contains(strings.Join(*notes, "|"), "CALL_EDITED_IN_TRADE") {
		t.Fatalf("notes %v", *notes)
	}
	h.r.dispatch(edited(1, "Exit this call"), tNow)
	h.r.waitIdle()
	if got := s.actions(); len(got) != 1 || got[0] != string(model.TGExit) {
		t.Fatalf("exit: %v", got)
	}
}

// A regex call edited with the same levels is not re-published; in the
// trade, new targets in the edit change nothing.
func TestRegexCallEdit(t *testing.T) {
	r := &scriptReader{res: agreeing}
	h, s, _ := newPipeline(t, r, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.r.dispatch(edited(1, realCall+"\n"), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 {
		t.Fatalf("same-level edit re-published: %d calls", c)
	}
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.r.dispatch(edited(1, strings.Replace(realCall, "202", "205", 1)), tNow)
	h.r.waitIdle()
	if c, f := s.counts(); c != 1 || f != 0 {
		t.Fatalf("held edit: calls %d follow-ups %v", c, s.actions())
	}
}

// A caller may edit a call long after posting it. While we still wait for
// it the new levels count; once it is bought an old post's edit does not.
func TestCallEditLateWhileWaiting(t *testing.T) {
	text := strings.Replace(vyomCall, "385", "402", 1)
	r := editScript(map[string]func() (LLMResult, error){text: func() (LLMResult, error) { return vyomReading("402"), nil }})
	for _, held := range []bool{false, true} {
		h, s, _ := armVyom(t, r)
		h.ctxs.outcome("42:1", TGEventArmed, tNow)
		if held {
			h.ctxs.outcome("42:1", TGEventEntered, tNow.Add(time.Minute))
		}
		now := tNow.Add(45 * time.Minute)
		m := edited(1, text)
		m.Posted, m.Sent = tNow, now
		h.r.dispatch(m, now)
		h.r.waitIdle()
		want := 2
		if held {
			want = 1
		}
		if c, _ := s.counts(); c != want {
			t.Errorf("held=%v: %d calls published, want %d", held, c, want)
		}
	}
}
