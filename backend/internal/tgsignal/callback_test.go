package tgsignal

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// restarted is a handler whose contexts come from a journal in which
// realCall (42:1) had the given outcomes, as after a restart.
func restarted(t *testing.T, outcome string) (*handler, *safeSink) {
	t.Helper()
	old, _, j := newPipeline(t, &scriptReader{res: agreeing}, true)
	old.r.dispatch(msg(1, realCall), tNow)
	old.r.waitIdle()
	if err := j.AddOutcome(42, 1, outcome); err != nil {
		t.Fatal(err)
	}
	h, s, _ := newPipeline(t, &scriptReader{res: readsActivate}, false)
	if _, err := h.ctxs.load(j, []int64{42}, Defaults{SLPct: 10}, tNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	return h, s
}

func clock(d time.Duration) string { return tNow.Add(d).In(time.Local).Format("15:04:05") }

func post(h *handler, m inMsg) {
	m.Sent = tNow.Add(2 * time.Minute)
	h.r.dispatch(m, m.Sent)
	h.r.waitIdle()
}

func soldAndArmed() string {
	return clock(0) + " ARMED: waits 90m | " + clock(time.Second) + " ENTERED | " + clock(time.Second) + " FILLED | " +
		clock(20*time.Second) + " EXIT: TG SL | " + clock(20*time.Second) + " ARMED: waits for the caller's Active"
}

// Bought on price, stopped, then tgsignal restarts: the caller's Active or
// price still reaches the call, the LLM's reading does not.
func TestSoldCallSurvivesRestart(t *testing.T) {
	for text, want := range map[string]int{"Active": 1, "➡️195🔥": 1, "Trade is on guys": 0} {
		h, s := restarted(t, soldAndArmed())
		if h.ctxs.byCall(42, 1) == nil {
			t.Fatal("not reopened")
		}
		post(h, msg(5, text))
		if got := s.actions(); len(got) != want || (want == 1 && got[0] != string(model.TGActivate)) {
			t.Errorf("%q: %v, want %d activate", text, got, want)
		}
	}
}

func TestReopenFollowsOrder(t *testing.T) {
	for out, want := range map[string]bool{
		"10:00:00 ARMED | 10:01:00 DROPPED":                                       false,
		"10:00:00 ARMED | 10:01:00 DROPPED | 10:01:01 ACTIVE":                     false,
		"10:00:00 ARMED | 10:01:00 DROPPED | 10:02:00 REPLACED":                   true,
		"10:00:00 ARMED | 10:01:00 ENTERED | 10:02:00 EXIT | 10:02:00 ARMED":      true,
		"10:01:00 DROPPED | 10:00:00 ARMED":                                       false, // joined from several rows
		"10:00:00 ARMED | 10:01:00 SUPERSEDED":                                    false,
		"10:00:00 ARMED | 10:01:00 SUPERSEDED | 10:02:00 ARMED | 10:02:00 ACTIVE": true,
	} {
		sent := time.Date(2026, 12, 22, 9, 59, 0, 0, time.UTC)
		if got := reopen(timedOutcome(out, 1, sent, time.UTC)); got != want {
			t.Errorf("%s: %v, want %v", out, got, want)
		}
	}
}

// superseded has call 42:1 (window 50 min) replaced by a newer one.
func superseded(t *testing.T) (*handler, *safeSink) {
	h, s, _ := newPipeline(t, &scriptReader{res: readsActivate}, false)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	h.ctxs.applyOutcome(model.TGOutcome{CallKey: "42:1", Event: TGEventArmed, ArmUntil: tNow.Add(50 * time.Minute)}, tNow)
	h.ctxs.outcome("42:1", TGEventSuperseded, tNow.Add(time.Minute))
	return h, s
}

// A replaced call comes back only on the caller's own Active or price in
// its thread.
func TestReplacedCallComesBackOnReply(t *testing.T) {
	for _, c := range []struct {
		name string
		m    inMsg
		want string
	}{
		{"active", reply(5, 1, "Active"), "activate"},
		{"price at entry", reply(5, 1, "➡️195🔥"), "activate"},
		{"price below entry", reply(5, 1, "➡️180"), ""},
		{"LLM reads activate", reply(5, 1, "Trade is on guys"), ""},
		{"not a reply", msg(5, "Active"), ""},
		{"cancel", reply(5, 1, "Cancel"), "cancel"},
	} {
		h, s := superseded(t)
		post(h, c.m)
		got := ""
		for _, f := range s.follows { // an unreplied one names no call: stratengine refuses it
			if f.CallKey() == "42:1" {
				got += string(f.Action)
			}
		}
		if got != c.want {
			t.Errorf("%s: %v, want %q", c.name, s.actions(), c.want)
		}
	}
	// Once only, until stratengine answers.
	h, s := superseded(t)
	post(h, reply(5, 1, "Active"))
	post(h, reply(6, 1, "Active 192"))
	if len(s.actions()) != 1 {
		t.Errorf("sent %v", s.actions())
	}
	// Its window is over.
	h, s = superseded(t)
	m := reply(5, 1, "Active")
	m.Sent = tNow.Add(51 * time.Minute)
	h.r.dispatch(m, m.Sent)
	h.r.waitIdle()
	if len(s.actions()) != 0 {
		t.Errorf("after the window: %v", s.actions())
	}
}

func TestReplacedCallSurvivesRestart(t *testing.T) {
	h, s := restarted(t, clock(0)+" ARMED: waits 90m | "+clock(time.Second)+" SUPERSEDED: replaced by call 42:9")
	if h.ctxs.hasOpen(42) {
		t.Error("counts as open")
	}
	post(h, reply(5, 1, "Active"))
	if a := s.actions(); len(a) != 1 || a[0] != "activate" {
		t.Errorf("actions %v", a)
	}
}
