package tgsignal

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// The past check only warns: falling candles do not change the call's state
// or ask the caller for another confirmation.
func TestPastFallingChangesNothing(t *testing.T) {
	now := time.Date(2026, 12, 22, 5, 26, 0, 0, time.UTC)
	cs := newContexts()
	tc, _ := cs.open(model.TGSignal{ChatID: 42, MsgID: 7, TriggerPaise: 14000, SLPaise: 13000}, true, now)
	cs.outcomeDetail("42:7", TGEventArmed, "x, waits 90m for Active", now)
	if !cs.claimActivate(tc) {
		t.Fatal("first confirmation not sent")
	}
	for _, ev := range []string{TGEventPastCheck, TGEventPastFalling} {
		cs.outcomeDetail("42:7", ev, "last 10 candles", now)
		if cs.claimActivate(tc) || tc.state != TGEventArmed {
			t.Fatalf("%s changed the call: state %s", ev, tc.state)
		}
	}
}
