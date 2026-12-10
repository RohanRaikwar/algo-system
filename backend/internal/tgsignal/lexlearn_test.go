package tgsignal

import (
	"context"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/tgsignal/lexicon"
)

var day1 = time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
var day2 = day1.AddDate(0, 0, 1)

func exitRead() LLMResult {
	return LLMResult{Kind: "follow_up", Action: "exit", Confidence: "high", AboutCall: true}
}

func testLearner(t *testing.T) (*learner, *[]string) {
	t.Helper()
	t.Cleanup(func() { lexicon.SetLearned(nil) })
	var alerts []string
	l := newLearner(5, 2, istLoc())
	l.alert = func(m string) { alerts = append(alerts, m) }
	return l, &alerts
}

func feed(l *learner, n int, at time.Time, text string, res LLMResult) {
	for i := 0; i < n; i++ {
		l.observe(text, res, linkReply, 42, at, callWaiting)
	}
}

// Five agreeing LLM reads on two days promote a shape: the lexicon then
// reads it strict, confidence "learned".
func TestLearnPromotes(t *testing.T) {
	l, _ := testLearner(t)
	feed(l, 3, day1, "Bhai jhatka kha liya", exitRead())
	feed(l, 1, day2, "jhaaatka kha liya 🙏", exitRead())
	if lexicon.Read("jhatka kha liya").Strict {
		t.Fatal("promoted after 4 reads")
	}
	feed(l, 1, day2, "jhatka kha liya", exitRead())
	r := lexicon.Read("bhai jhatka kha liya")
	if r.StrictKind() != lexicon.KindExit || r.Confidence != lexicon.ConfLearned {
		t.Fatalf("not learned: %+v", r)
	}
	if st := l.status(); st.Learned != 1 {
		t.Fatalf("status %+v", st)
	}
}

func TestLearnOneDayNoPromote(t *testing.T) {
	l, _ := testLearner(t)
	feed(l, 9, day1, "jhatka kha liya", exitRead())
	if lexicon.Read("jhatka kha liya").Strict {
		t.Fatal("promoted on one day")
	}
}

func TestLearnDisagreeBlocks(t *testing.T) {
	l, _ := testLearner(t)
	feed(l, 3, day1, "jhatka kha liya", exitRead())
	feed(l, 1, day1, "jhatka kha liya", LLMResult{Kind: "noise", Action: "none", Confidence: "high"})
	feed(l, 5, day2, "jhatka kha liya", exitRead())
	if lexicon.Read("jhatka kha liya").Strict {
		t.Fatal("promoted after a disagreement")
	}
}

// Only confident reads of posts linked to one call count.
func TestLearnIgnoresWeakEvidence(t *testing.T) {
	l, _ := testLearner(t)
	for _, at := range []time.Time{day1, day2} {
		for i := 0; i < 5; i++ {
			l.observe("jhatka kha liya", exitRead(), linkGuess, 42, at, callWaiting)
			low := exitRead()
			low.Confidence = "medium"
			l.observe("jhatka kha liya", low, linkReply, 42, at, callWaiting)
			notAbout := exitRead()
			notAbout.AboutCall = false
			l.observe("jhatka kha liya", notAbout, linkReply, 42, at, callWaiting)
		}
	}
	if len(l.shapes) != 0 {
		t.Fatalf("learned from weak reads: %+v", l.shapes)
	}
}

func TestLearnNotLearnable(t *testing.T) {
	l, _ := testLearner(t)
	for _, text := range []string{"jhatka mat khana", "jhatka?", "jhatka 22800 ce", "exit", "bhai"} {
		feed(l, 5, day1, text, exitRead())
		feed(l, 5, day2, text, exitRead())
	}
	if len(l.shapes) != 0 {
		t.Fatalf("learned %+v", l.shapes)
	}
}

// One audit disagreement demotes a learned shape at once, with an alert;
// it is never promoted again by itself.
func TestLearnedDemotedOnAudit(t *testing.T) {
	l, alerts := testLearner(t)
	feed(l, 3, day1, "jhatka kha liya", exitRead())
	feed(l, 2, day2, "jhatka kha liya", exitRead())
	l.audit("jhatka kha liya", false, LLMResult{Kind: "noise", Action: "none", Reason: "a joke"}, day2)
	if lexicon.Read("jhatka kha liya").Strict {
		t.Fatal("still learned")
	}
	if len(*alerts) != 1 || !strings.Contains((*alerts)[0], "jhatka kha liya") {
		t.Fatalf("alerts %v", *alerts)
	}
	feed(l, 9, day2, "jhatka kha liya", exitRead())
	if lexicon.Read("jhatka kha liya").Strict {
		t.Fatal("promoted again")
	}
	if st := l.status(); st.Rejected != 1 || st.Learned != 0 {
		t.Fatalf("status %+v", st)
	}
}

// Saved shapes come back after a restart.
func TestLearnLoad(t *testing.T) {
	l, _ := testLearner(t)
	var saved []learnShape
	l.save = func(s learnShape) { saved = append(saved, s) }
	feed(l, 3, day1, "jhatka kha liya", exitRead())
	feed(l, 2, day2, "jhatka kha liya", exitRead())
	lexicon.SetLearned(nil)
	l2, _ := testLearner(t)
	l2.load([]learnShape{saved[len(saved)-1]})
	if lexicon.Read("jhatka kha liya").StrictKind() != lexicon.KindExit {
		t.Fatal("not loaded")
	}
}

// A confusing post's prompt hint carries the confidence, why, and past
// LLM reads of similar shapes.
func TestLearnHintExamples(t *testing.T) {
	l, _ := testLearner(t)
	feed(l, 3, day1, "jhatka kha liya", exitRead())
	h := l.hint("exit karna hai jhatka")
	for _, want := range []string{"confidence low", "unknown: jhatka", `"jhatka kha liya" was read as exit (3×)`} {
		if !strings.Contains(h, want) {
			t.Errorf("hint %q lacks %q", h, want)
		}
	}
}

// End to end: a learned shape exits a held trade locally, the LLM audit
// disagrees, the shape is demoted and the next such post goes to the LLM.
func TestLearnedLocalExitAudited(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	l, alerts := testLearner(t)
	h.learn = l
	feed(l, 3, day1, "jhatka kha liya", exitRead())
	feed(l, 2, day2, "jhatka kha liya", exitRead())
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	r.res = LLMResult{Kind: "noise", Action: "none", Confidence: "high", Reason: "joke"}
	h.onMessage(context.Background(), reply(2, 1, "jhatka kha liya"), tNow)
	h.r.waitIdle()
	if len(s.follows) != 1 || s.follows[0].Action != "exit" {
		t.Fatalf("follows %+v", s.follows)
	}
	if lexicon.Read("jhatka kha liya").Strict || len(*alerts) != 1 {
		t.Fatalf("not demoted: alerts %v", *alerts)
	}
}

// The dashboard's veto: reject stops a learned shape at once; reset
// counts it again from zero.
func TestLearnSetFromDashboard(t *testing.T) {
	l, _ := testLearner(t)
	feed(l, 3, day1, "jhatka kha liya", exitRead())
	feed(l, 2, day2, "jhatka kha liya", exitRead())
	if !l.apply(model.TGLexLearnCmd{Shape: "jhatka kha liya", Action: "reject"}, day2) || lexicon.Read("jhatka kha liya").Strict {
		t.Fatal("reject")
	}
	if !l.apply(model.TGLexLearnCmd{Shape: "jhatka kha liya", Action: "reset"}, day2) || l.shapes["jhatka kha liya"].Agree != 0 {
		t.Fatal("reset")
	}
	if l.apply(model.TGLexLearnCmd{Shape: "nope", Action: "reject"}, day2) {
		t.Fatal("unknown shape applied")
	}
}

// The learn replay rebuilds each day's calls and their outcomes from the
// journal: reads of posts on a closed call are no evidence against a
// shape, reads in a trade context are, and the live lexicon stays as it is.
func TestLearnReplayJournal(t *testing.T) {
	exit := `{"kind":"follow_up","action":"exit","about_call":true,"confidence":"high"}`
	none := `{"kind":"noise","action":"none","confidence":"high","reason":"call already closed"}`
	day := func(base time.Time) *Journal {
		j := outcomeJournal(t)
		at := func(min int) time.Time { return base.Add(time.Duration(min) * time.Minute) }
		add := func(id, replyTo, min int, text, llm, verdict string) {
			if err := j.Record(Entry{ChatID: 42, MsgID: id, ReplyTo: replyTo, SentAt: at(min), Text: text, Verdict: verdict, LLM: llm}); err != nil {
				t.Fatal(err)
			}
		}
		add(1, 0, 0, realCall, "", VerdictSent)
		_ = j.AddOutcome(42, 1, at(0).Add(time.Second).In(istLoc()).Format("15:04:05")+" ARMED +1ms: x, waits 90m")
		add(2, 1, 1, "jhatka kha liya", exit, VerdictFollowUp)
		add(3, 0, 2, "jhatka kha liya", exit, VerdictFollowUp) // latest
		_ = j.AddOutcome(42, 1, at(3).In(istLoc()).Format("15:04:05")+" DROPPED +1ms: caller exit")
		add(4, 1, 4, "jhatka kha liya", none, VerdictContext) // call closed: no evidence
		add(5, 0, 5, "chalo nikal", exit, VerdictNoise)       // no open call: not counted
		return j
	}
	rp := NewLearnReplay(5, 2)
	for _, base := range []time.Time{day1, day2, day2.AddDate(0, 0, 1)} {
		if err := rp.Feed(day(base), time.Time{}, Defaults{}); err != nil {
			t.Fatal(err)
		}
	}
	shapes := rp.Shapes()
	if len(shapes) != 1 || shapes[0].Shape != "jhatka kha liya" || shapes[0].State != shapeLearned || shapes[0].Disagree != 0 {
		t.Fatalf("shapes %+v", shapes)
	}
	if lexicon.Read("jhatka kha liya").Strict {
		t.Fatal("replay changed the live lexicon")
	}
}

// A "no" that comes from the trade's state, not the wording, is no
// evidence: the call was closed, or an Active came for a call already
// confirmed (Dec replay: "active call" was rejected because the LLM said
// the call was closed).
func TestLearnIgnoresStateDisagreement(t *testing.T) {
	l, _ := testLearner(t)
	none := LLMResult{Kind: "noise", Action: "none", Confidence: "high", Reason: "call already closed"}
	feed(l, 3, day1, "jhatka kha liya", exitRead())
	l.observe("jhatka kha liya", none, linkReply, 42, day1, callClosed)
	feed(l, 2, day2, "jhatka kha liya", exitRead())
	if lexicon.Read("jhatka kha liya").StrictKind() != lexicon.KindExit {
		t.Fatalf("closed-call read counted: %+v", l.shapes["jhatka kha liya"])
	}

	active := LLMResult{Kind: "follow_up", Action: "activate", Confidence: "high", AboutCall: true}
	for i := 0; i < 3; i++ {
		l.observe("chalo shuru", active, linkReply, 42, day1, callWaiting)
	}
	l.observe("chalo shuru", none, linkReply, 42, day1, callHeld)
	if s := l.shapes["chalo shuru"]; s.State != shapeCandidate || s.Disagree != 0 {
		t.Fatalf("Active on a held call counted: %+v", s)
	}
	// The same "no" while the call waits for its Active is a real one.
	l.observe("chalo shuru", none, linkReply, 42, day1, callWaiting)
	if s := l.shapes["chalo shuru"]; s.State != shapeRejected {
		t.Fatalf("real disagreement ignored: %+v", s)
	}
}
