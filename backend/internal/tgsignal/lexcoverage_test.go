package tgsignal

import (
	"path/filepath"
	"testing"
	"time"
)

func TestLexCoverage(t *testing.T) {
	j, err := OpenJournal(filepath.Join(t.TempDir(), "j.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	add := func(id, replyTo int, text string, llm any, verdict string) {
		if err := j.Record(Entry{ChatID: 42, MsgID: id, ReplyTo: replyTo, SentAt: tNow, Text: text, LLM: llm, Verdict: verdict}); err != nil {
			t.Fatal(err)
		}
	}
	exit := LLMResult{Kind: "follow_up", Action: "exit"}
	add(1, 0, realCall, nil, VerdictSent)
	add(2, 1, "bahar aa jao", exit, VerdictFollowUp)        // read
	add(3, 1, "ab side ho jao bhai", exit, VerdictFollowUp) // missed: no intent
	add(4, 1, "ab side ho jao sab", exit, VerdictFollowUp)  // same shape family
	add(5, 1, "hold karo", exit, VerdictFollowUp)           // disagree: HOLD strict vs exit
	add(6, 0, "good morning", nil, VerdictSkipped)          // not trade context
	rows, err := j.LexRows(tNow.Add(-time.Hour), 0)
	if err != nil || len(rows) != 6 {
		t.Fatalf("rows %d %v", len(rows), err)
	}
	rep := LexCoverage(rows)
	if len(rep.Missed) != 2 || rep.Missed[0].Action != "exit" {
		t.Fatalf("missed %+v", rep.Missed)
	}
	if len(rep.Disagree) != 1 || rep.Disagree[0].Text != "hold karo" || rep.Disagree[0].Lexicon != "HOLD" {
		t.Fatalf("disagree %+v", rep.Disagree)
	}
	if rep.Unknown[0].Word != "side" || rep.Unknown[0].Count != 2 {
		t.Fatalf("unknown %+v", rep.Unknown)
	}
	if r := rep.Rate[42]; r != [2]int{2, 4} {
		t.Fatalf("rate %v, want 2 of 4 trade posts read", r)
	}
}
