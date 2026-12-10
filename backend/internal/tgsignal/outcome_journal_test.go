package tgsignal

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func outcomeJournal(t *testing.T) *Journal {
	t.Helper()
	j, err := OpenJournal(filepath.Join(t.TempDir(), "j.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

func sentOutcome(t *testing.T, j *Journal, id int) string {
	t.Helper()
	rows, err := j.since(42, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.msgID == id && r.verdict == VerdictSent {
			return r.outcome
		}
	}
	t.Fatalf("no SENT row for %d", id)
	return ""
}

// A call armed on the regex is published before the LLM check and
// journaled after it; stratengine's ARMED comes back in ~0.5 s, before the
// row exists. The event is kept and lands on the row when it is written
// (Dec 8-10: 42 of 59 calls had no ARMED in the journal).
func TestAddOutcomeBeforeRecord(t *testing.T) {
	j := outcomeJournal(t)
	if err := j.AddOutcome(42, 1, "09:00:01 ARMED +500ms: x, waits 90m"); err != nil {
		t.Fatal(err)
	}
	if err := j.Record(Entry{ChatID: 42, MsgID: 1, SentAt: tNow, Text: realCall, Verdict: VerdictSent}); err != nil {
		t.Fatal(err)
	}
	_ = j.AddOutcome(42, 1, "09:00:05 ACTIVE +4000ms: y")
	if got := sentOutcome(t, j, 1); got != "09:00:01 ARMED +500ms: x, waits 90m | 09:00:05 ACTIVE +4000ms: y" {
		t.Fatalf("outcome %q", got)
	}
}

// A caller's edit of the call adds a newer row of the same message; the
// call's events still go to its SENT row (Dec 8 #192753: DROPPED was on
// the edit row, so a restart reopened the dropped call).
func TestAddOutcomeGoesToCallRow(t *testing.T) {
	j := outcomeJournal(t)
	_ = j.Record(Entry{ChatID: 42, MsgID: 1, SentAt: tNow, Text: realCall, Verdict: VerdictSent})
	_ = j.AddOutcome(42, 1, "09:00:01 ARMED +500ms: x")
	_ = j.Record(Entry{ChatID: 42, MsgID: 1, Edited: true, SentAt: tNow, Text: realCall, Verdict: VerdictContext, Reason: "edit: same call, nothing changed"})
	_ = j.AddOutcome(42, 1, "10:30:01 DROPPED +1ms: expired")
	if got := sentOutcome(t, j, 1); !strings.Contains(got, "ARMED") || !strings.Contains(got, "DROPPED") {
		t.Fatalf("outcome %q", got)
	}
}

// Journals written before the fix have a call's events spread over its
// rows; the reader joins them, so a restart and the replay see them all.
func TestSinceJoinsSplitOutcomes(t *testing.T) {
	j := outcomeJournal(t)
	if _, err := j.db.Exec(`INSERT INTO messages (chat_id, msg_id, sent_at, text, verdict, outcome) VALUES
		(42, 1, ?, ?, 'SENT', '09:00:01 ARMED +1ms: a'),
		(42, 1, ?, ?, 'CONTEXT', '10:30:01 DROPPED +1ms: b')`, tNow, realCall, tNow, realCall); err != nil {
		t.Fatal(err)
	}
	if got := sentOutcome(t, j, 1); got != "09:00:01 ARMED +1ms: a | 10:30:01 DROPPED +1ms: b" {
		t.Fatalf("outcome %q", got)
	}
}
