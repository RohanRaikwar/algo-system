package tgsignal

import (
	"path/filepath"
	"testing"
	"time"
)

func TestMissKind(t *testing.T) {
	for _, c := range []struct {
		verdict, reason string
		llm             bool
		want            string
	}{
		{VerdictSent, "regex", false, ""},
		{VerdictSent, "armed on regex, regex + LLM agree: call", true, ""},
		{VerdictSent, "armed on regex, regex + LLM agree: call; targets from LLM [20200 22100]", true, MissTargets},
		{VerdictSent, "LLM only (regex: not a call): call", true, MissCall},
		{VerdictFollowUp, "exit", true, MissFollowUp},
		{VerdictFollowUp, "fast exit (local, LLM audits)", false, ""},
		{VerdictFollowUp, "caller says Active", false, ""},
		{VerdictNoise, "chat", true, ""},
	} {
		if got := missKind(c.verdict, c.reason, c.llm); got != c.want {
			t.Errorf("%s %q llm=%v: %q, want %q", c.verdict, c.reason, c.llm, got, c.want)
		}
	}
}

func TestShapeAndGroup(t *testing.T) {
	if s := Shape("  Target  ab 210 aur 230.5 RAKHO "); s != "target ab # aur # rakho" {
		t.Fatalf("shape %q", s)
	}
	ms := []Miss{
		{ChatID: 1, Kind: MissFollowUp, Text: "target ab 210 rakho"},
		{ChatID: 1, Kind: MissFollowUp, Text: "Target ab 300 rakho"},
		{ChatID: 1, Kind: MissCall, Text: "nifty 26000 ce 120 ke upar"},
		{ChatID: 2, Kind: MissFollowUp, Text: "target ab 210 rakho"},
	}
	g := GroupMisses(ms)
	if len(g) != 3 || g[0].Count != 2 || g[0].ChatID != 1 || g[0].Last.Text != "Target ab 300 rakho" {
		t.Fatalf("groups %+v", g)
	}
}

func TestJournalMisses(t *testing.T) {
	j, err := OpenJournal(filepath.Join(t.TempDir(), "tg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	at := time.Now().Add(-time.Hour)
	for i, e := range []Entry{
		{ChatID: 1, MsgID: 1, Text: "BUY NIFTY 26000 CE ABOVE 120 SL 105", Verdict: VerdictSent, Reason: "regex", LLM: nil},
		{ChatID: 1, MsgID: 2, Text: "nifty 26000 ce 120 ke upar", Verdict: VerdictSent, Reason: "LLM only (regex: not a call): call", LLM: LLMResult{Kind: "new_call"}},
		{ChatID: 1, MsgID: 3, Text: "jaldi bahar niklo sab", Verdict: VerdictFollowUp, Reason: "exit now", LLM: LLMResult{Kind: "follow_up", Action: "exit"}},
		{ChatID: 1, MsgID: 4, Text: "Active", Verdict: VerdictFollowUp, Reason: "caller says Active"},
		{ChatID: 2, MsgID: 5, Text: "hello", Verdict: VerdictNoise, Reason: "chat", LLM: LLMResult{Kind: "noise"}},
	} {
		e.SentAt = at.Add(time.Duration(i) * time.Second)
		if err := j.Record(e); err != nil {
			t.Fatal(err)
		}
	}
	ms, counts, err := j.Misses(at.Add(-time.Minute), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].Kind != MissCall || ms[1].Kind != MissFollowUp {
		t.Fatalf("misses %+v", ms)
	}
	if c := counts[1]; c != [2]int{2, 2} {
		t.Fatalf("chat 1 counts %v, want 2 code 2 LLM", c)
	}
	if _, ok := counts[2]; ok {
		t.Fatal("noise counted")
	}
}
