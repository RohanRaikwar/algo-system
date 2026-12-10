package tgsignal

import (
	"path/filepath"
	"testing"
	"time"
)

// The replay rebuilds each chat's open calls from the journal (calls and
// their timed outcome events) and links every unreplied post with the
// new rules; it reports the posts whose call differs from "the latest
// open call".
func TestReplayLinks(t *testing.T) {
	j, err := OpenJournal(filepath.Join(t.TempDir(), "j.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	ist := time.FixedZone("IST", 5*3600+1800)
	at := func(hms string) time.Time {
		tt, _ := time.ParseInLocation("2006-01-02 15:04:05", "2026-12-10 "+hms, ist)
		return tt
	}
	add := func(id, replyTo int, hms, text, verdict string) {
		if err := j.Record(Entry{ChatID: 42, MsgID: id, ReplyTo: replyTo, SentAt: at(hms), Text: text, Verdict: verdict}); err != nil {
			t.Fatal(err)
		}
	}
	add(1, 0, "09:20:00", realCall, VerdictSent)
	_ = j.AddOutcome(42, 1, "09:20:01 ARMED +1ms: x")
	add(2, 0, "09:21:00", "Exit", VerdictFollowUp) // one open call: latest
	add(3, 0, "09:30:00", "🟢 BUY NIFTY PE 22800\n\n💰 Entry: Near Above 191.00\n🎯 Target:1st: ₹202.00 , 2ND:221 \n🛑 Stop Loss: ₹182.00", VerdictSent)
	_ = j.AddOutcome(42, 3, "09:30:01 ARMED +1ms: x | 09:31:00 ENTERED +1ms: y")
	add(4, 0, "09:32:00", "Active", VerdictFollowUp) // waiting call 1, not the latest 3
	add(5, 0, "09:33:00", "Exit", VerdictFollowUp)   // guess
	add(6, 3, "09:34:00", "Exit", VerdictFollowUp)   // reply: not replayed
	_ = j.AddOutcome(42, 1, "09:40:00 DROPPED +1ms: z")
	add(7, 0, "09:41:00", "Exit", VerdictFollowUp) // call 1 closed: latest = 3

	rep, err := j.ReplayLinks(time.Time{}, 0, Defaults{}, ist)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Kinds["latest"] != 2 || rep.Kinds["scored"] != 1 || rep.Kinds["guess"] != 1 || rep.Posts != 4 {
		t.Fatalf("kinds %v posts %d", rep.Kinds, rep.Posts)
	}
	if len(rep.Changed) != 1 || rep.Changed[0].MsgID != 4 || rep.Changed[0].Old != 3 || rep.Changed[0].New != 1 {
		t.Fatalf("changed %+v", rep.Changed)
	}
	if len(rep.Guesses) != 1 || rep.Guesses[0].MsgID != 5 {
		t.Fatalf("guesses %+v", rep.Guesses)
	}
}
