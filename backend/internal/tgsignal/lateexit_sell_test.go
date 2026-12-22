package tgsignal

import (
	"context"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// A clear exit in the held call's thread, late but within the limit, sells.
func TestLateExitSellsHeldCall(t *testing.T) {
	h, s, j, notes, alerts := ambiguousSetup(t, nil)
	h.lateExitMax = 5 * time.Minute
	m := lateExit(3, "Exit", 3*time.Minute)
	m.ReplyTo = 2
	h.onMessage(context.Background(), m, tNow)
	h.onMessage(context.Background(), m, tNow) // the poll's copy
	if len(s.follows) != 1 {
		t.Fatalf("follow-ups %+v", s.follows)
	}
	f := s.follows[0]
	if f.Action != model.TGExit || f.ReplyToMsgID != 2 || !f.SentAt.Equal(m.Sent) || !f.LateUntil.Equal(m.Sent.Add(5*time.Minute)) {
		t.Fatalf("follow-up %+v", f)
	}
	if v := journalVerdict(t, j, 3); v != VerdictFollowUp {
		t.Fatalf("verdict %q", v)
	}
	if len(notes["42:2"]) != 1 || !strings.Contains(notes["42:2"][0], "LATE_EXIT_SENT") || len(*alerts) != 1 {
		t.Fatalf("notes %v alerts %v", notes, *alerts)
	}
}

// Anything less clear, or too late, sells nothing and tells the operator.
func TestLateExitOnlyAlerts(t *testing.T) {
	reply := func(text string, age time.Duration, to int) inMsg {
		m := lateExit(3, text, age)
		m.ReplyTo = to
		return m
	}
	edit := reply("Exit", 3*time.Minute, 2)
	edit.Edited, edit.Posted = true, edit.Sent.Add(-time.Minute)
	for _, c := range []struct {
		name string
		max  time.Duration
		m    inMsg
	}{
		{"past the limit", 5 * time.Minute, reply("Exit", 5*time.Minute+time.Second, 2)},
		{"no reply", 5 * time.Minute, reply("Exit", 3*time.Minute, 0)},
		{"call not bought", 5 * time.Minute, reply("Exit", 3*time.Minute, 1)},
		{"not only an exit", 5 * time.Minute, reply("Exit now, market looks very weak today friends", 3*time.Minute, 2)},
		{"cancel", 5 * time.Minute, reply("Avoid", 3*time.Minute, 2)},
		{"an edit", 5 * time.Minute, edit},
		{"switched off", 0, reply("Exit", 3*time.Minute, 2)},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, s, _, _, alerts := ambiguousSetup(t, nil)
			h.lateExitMax = c.max
			h.onMessage(context.Background(), c.m, tNow)
			if len(s.follows) != 0 {
				t.Fatalf("sold: %+v", s.follows)
			}
			if len(*alerts) != 1 {
				t.Fatalf("alerts %v", *alerts)
			}
		})
	}
}

// A late call or "Active" never opens or confirms a trade.
func TestLateCallAndActiveNeverTrade(t *testing.T) {
	h, s, _, _, _ := ambiguousSetup(t, nil)
	h.lateExitMax = 5 * time.Minute
	n := len(s.calls)
	h.onMessage(context.Background(), lateExit(5, realCall, 2*time.Minute), tNow)
	a := lateExit(6, "Active", 2*time.Minute)
	a.ReplyTo = 1
	h.onMessage(context.Background(), a, tNow)
	if len(s.calls) != n || len(s.follows) != 0 {
		t.Fatalf("calls %d → %d, follow-ups %+v", n, len(s.calls), s.follows)
	}
}

// Fetched again after a restart, a message the last run handled is not
// handled twice; one it never read is.
func TestRestartSkipsHandledMessages(t *testing.T) {
	h, s, _ := newTestHandler(t, nil)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.seen, h.texts = map[string]time.Time{}, map[string]*msgTexts{} // a new process
	h.started = tNow.Add(time.Second)
	h.onMessage(context.Background(), msg(1, realCall), tNow.Add(10*time.Second))
	if len(s.calls) != 1 {
		t.Fatalf("%d calls, want the first only", len(s.calls))
	}
	h.onMessage(context.Background(), msg(2, call22800), tNow.Add(10*time.Second))
	if len(s.calls) != 2 {
		t.Fatalf("%d calls, want the unread one too", len(s.calls))
	}
}
