package tgsignal

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// diffsAfter applies events (one second apart) to a fresh call and returns
// what the shared state machine reported.
func diffsAfter(events ...string) (*contexts, []string) {
	cs := newContexts()
	var got []string
	cs.onDiff = func(d model.TGStateDiff) { got = append(got, d.Have+" / "+d.Want+" after "+d.Event) }
	cs.open(model.TGSignal{ChatID: 42, MsgID: 1}, true, tNow)
	for i, e := range events {
		cs.outcome("42:1", e, tNow.Add(time.Duration(i)*time.Second))
	}
	return cs, got
}

func TestShadowAgreesOnUsualCalls(t *testing.T) {
	for _, s := range []string{
		"ARMED FIRST_TICK ACTIVE ENTERED FILLED LATE_FILL SL_RAISED EXIT",
		"ARMED ENTERED FILLED CONFIRMED_IN_TRADE EXIT",
		"ARMED ENTERED FILLED EXIT ARMED ACTIVE ENTERED FILLED EXIT",
		"ARMED ACTIVE REPLACED ACTIVE DROPPED",
		"PARKED ARMED AT_STOP_WAITING DROPPED",
		"ARMED ENTERED ENTRY_REFUSED",
		"REFUSED",
	} {
		if _, got := diffsAfter(strings.Fields(s)...); len(got) != 0 {
			t.Errorf("%s: %q", s, got)
		}
	}
}

// The current logic closes a held call when an edit of it is refused. The
// difference is reported once and changes nothing.
func TestShadowReportsAndChangesNothing(t *testing.T) {
	cs, got := diffsAfter("ARMED", "ENTERED", "FILLED", "REFUSED", "SL_RAISED")
	if len(got) != 1 || got[0] != "closed / held after REFUSED" {
		t.Fatalf("diffs %q", got)
	}
	if tc := cs.byCall(42, 1); !cs.isClosed(tc) {
		t.Fatal("the shadow changed the call's state")
	}
}

// A call sold and armed again is reopened after a restart, as its events say.
func TestShadowAgreesOnReopen(t *testing.T) {
	h, _, j := newPipeline(t, nil, true)
	h.r.dispatch(msg(1, realCall), tNow)
	h.r.waitIdle()
	if err := j.AddOutcome(42, 1, soldAndArmed()); err != nil {
		t.Fatal(err)
	}
	cs := newContexts()
	var got []model.TGStateDiff
	cs.onDiff = func(d model.TGStateDiff) { got = append(got, d) }
	if n, err := cs.load(j, []int64{42}, Defaults{SLPct: 10}, tNow); err != nil || n != 1 || len(got) != 0 {
		t.Fatalf("reopened %d, %v, diffs %+v", n, err, got)
	}
}
