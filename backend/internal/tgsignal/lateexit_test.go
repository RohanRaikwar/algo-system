package tgsignal

import (
	"context"
	"strings"
	"testing"
	"time"
)

// lateExit is an "Exit" sent age before tNow.
func lateExit(id int, text string, age time.Duration) inMsg {
	m := msg(id, text)
	m.Sent = tNow.Add(-age)
	return m
}

// An exit that arrives after TG_MAX_AGE is not acted on, and never dropped
// silently: LATE_EXIT in the journal, a note on every open call and one
// operator alert, whichever source delivers it again.
func TestLateExitIsReportedOnce(t *testing.T) {
	h, s, j, notes, alerts := ambiguousSetup(t, nil)
	h.status = newStatusTracker(Config{})
	m := lateExit(3, "Exit", 61*time.Second)
	h.onMessage(context.Background(), m, tNow)
	h.onMessage(context.Background(), m, tNow) // the poll's copy
	if len(s.follows) != 0 {
		t.Fatalf("acted on a late exit: %+v", s.follows)
	}
	if v := journalVerdict(t, j, 3); v != VerdictLateExit {
		t.Fatalf("verdict %q", v)
	}
	if len(*alerts) != 1 || !strings.Contains((*alerts)[0], `"Exit"`) || !strings.Contains((*alerts)[0], "1, 2") {
		t.Fatalf("alerts %v", *alerts)
	}
	for _, k := range []string{"42:1", "42:2"} {
		if len(notes[k]) != 1 || !strings.Contains(notes[k][0], "LATE_EXIT") {
			t.Fatalf("notes %s: %v", k, notes[k])
		}
	}
	if n := h.status.snapshot(time.Now()).Verdicts[VerdictLateExit]; n != 1 {
		t.Fatalf("counted %d late exits", n)
	}
}

// A late reply names its call: only that call is reported.
func TestLateExitReplyNamesItsCall(t *testing.T) {
	h, _, _, notes, alerts := ambiguousSetup(t, nil)
	m := lateExit(3, "Sl Hit", 5*time.Minute)
	m.ReplyTo = 2
	h.onMessage(context.Background(), m, tNow)
	if len(*alerts) != 1 || len(notes["42:2"]) != 1 || len(notes["42:1"]) != 0 {
		t.Fatalf("alerts %v notes %v", *alerts, notes)
	}
}

// Late posts that end nothing we hold stay quiet.
func TestLateMessagesThatNeedNoAlert(t *testing.T) {
	cases := []struct {
		name string
		m    func() inMsg
		prep func(h *handler)
	}{
		{"not an exit", func() inMsg { return lateExit(3, "good morning", time.Hour) }, nil},
		{"negated exit", func() inMsg { return lateExit(3, "exit mat karo", time.Hour) }, nil},
		{"no open call", func() inMsg { return lateExit(3, "Exit", time.Hour) }, func(h *handler) {
			h.ctxs.outcome("42:1", TGEventDropped, tNow)
			h.ctxs.outcome("42:2", TGEventExit, tNow)
		}},
		{"reply to a closed call", func() inMsg {
			m := lateExit(3, "Exit", time.Hour)
			m.ReplyTo = 2
			return m
		}, func(h *handler) { h.ctxs.outcome("42:2", TGEventExit, tNow) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, _, j, _, alerts := ambiguousSetup(t, nil)
			if c.prep != nil {
				c.prep(h)
			}
			h.onMessage(context.Background(), c.m(), tNow)
			if len(*alerts) != 0 {
				t.Fatalf("alerts %v", *alerts)
			}
			if v := journalVerdict(t, j, 3); v != VerdictOld {
				t.Fatalf("verdict %q", v)
			}
		})
	}
}

// A reaction on an exit read long ago arrives as an edit with the same
// text, also after a restart forgot what was seen: no alert. An edit that
// turns an old post into an exit is one.
func TestLateExitEdits(t *testing.T) {
	h, _, _, _, alerts := ambiguousSetup(t, nil)
	for id, text := range map[int]string{3: "Exit", 4: "hold"} {
		if err := h.journal.Record(Entry{ChatID: 42, MsgID: id, SentAt: tNow.Add(-time.Hour), Text: text, Verdict: VerdictFollowUp}); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(id int) inMsg {
		m := msg(id, "Exit")
		m.Edited, m.Posted = true, tNow.Add(-time.Hour)
		return m
	}
	h.onMessage(context.Background(), edit(3), tNow)
	h.onMessage(context.Background(), edit(5), tNow) // never seen before: what changed is unknown
	if len(*alerts) != 0 {
		t.Fatalf("reaction alerted: %v", *alerts)
	}
	h.onMessage(context.Background(), edit(4), tNow)
	if len(*alerts) != 1 {
		t.Fatalf("edit into an exit: %v", *alerts)
	}
}

// A late "Avoid" would have stopped a waiting call from buying.
func TestLateCancelIsReported(t *testing.T) {
	h, _, _, _, alerts := ambiguousSetup(t, nil)
	h.onMessage(context.Background(), lateExit(3, "Avoid", 2*time.Minute), tNow)
	if len(*alerts) != 1 {
		t.Fatalf("alerts %v", *alerts)
	}
}

// The status shows how long stratengine's outcomes take to reach us today.
func TestStatusOutcomeLag(t *testing.T) {
	st := newStatusTracker(Config{})
	now := time.Now()
	if st.snapshot(now).Outcomes != nil {
		t.Fatal("outcomes shown before the first one")
	}
	st.outcome(40*time.Millisecond, now)
	st.outcome(10*time.Millisecond, now)
	st.outcome(-time.Millisecond, now) // clock step
	o := st.snapshot(now).Outcomes
	if o == nil || o.Count != 3 || o.LastLagMS != 0 || o.MaxLagMS != 40 {
		t.Fatalf("outcomes %+v", o)
	}
	if st.snapshot(now.AddDate(0, 0, 1)).Outcomes != nil {
		t.Fatal("yesterday's outcomes shown")
	}
}
