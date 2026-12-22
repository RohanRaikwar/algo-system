package tgsignal

import (
	"strings"
	"testing"
	"time"
)

func editedAt(id int, text string, at time.Time) inMsg {
	m := edited(id, text)
	m.Sent = at
	return m
}

// The caller edits the entry 385 → 402 and back to 385: the call ends on
// 385. A reaction (same text, later edit time) and a late copy of an older
// text change nothing.
func TestCallEditBackToFirstText(t *testing.T) {
	other := strings.Replace(vyomCall, "385", "402", 1)
	r := editScript(map[string]func() (LLMResult, error){other: func() (LLMResult, error) { return vyomReading("402"), nil }})
	h, s, _ := armVyom(t, r)
	step := func(text string, at time.Duration, wantCalls int, wantEntry int64) {
		t.Helper()
		now := tNow.Add(at)
		h.r.dispatch(editedAt(1, text, now), now)
		h.r.waitIdle()
		if c, f := s.counts(); c != wantCalls || f != 0 {
			t.Fatalf("calls %d want %d, follow-ups %v", c, wantCalls, s.actions())
		}
		if got := s.calls[len(s.calls)-1].TriggerPaise; got != wantEntry {
			t.Fatalf("entry %d, want %d", got, wantEntry)
		}
	}
	step(other, 5*time.Second, 2, 40200)
	step(vyomCall, 10*time.Second, 3, 38500)
	step(vyomCall, 12*time.Second, 3, 38500) // a reaction
	step(other, 5*time.Second, 3, 38500)     // the poll's late copy
}
