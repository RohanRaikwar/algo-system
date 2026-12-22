package stratengine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// Outcomes reach the stream in the order they happened.
func TestOutcomesReachTheStreamInOrder(t *testing.T) {
	svc, _ := tgService(&offlineFake{})
	parkRedis(t, svc)
	const n = 200
	for i := range n {
		svc.publishTGOutcomeAsync(strategy.TelegramSignalName, "1:2", "E", fmt.Sprint(i))
	}
	c := svc.redisWriter.Client()
	waitFor(t, func() bool { return c.XLen(context.Background(), model.TGOutcomeStream).Val() == n })
	for i, m := range c.XRange(context.Background(), model.TGOutcomeStream, "-", "+").Val() {
		var o model.TGOutcome
		if err := json.Unmarshal([]byte(m.Values["p"].(string)), &o); err != nil || o.Detail != fmt.Sprint(i) {
			t.Fatalf("entry %d is %q (%v)", i, o.Detail, err)
		}
	}
}

// ARMED carries the end of the arm window, EXIT its kind: code needs no
// detail text.
func TestOutcomeTypedFields(t *testing.T) {
	svc, _ := tgService(&offlineFake{})
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, time.UTC)
	if o := svc.tgOutcome("1:2", "ARMED", "x", now); !o.ArmUntil.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("arm until %v", o.ArmUntil)
	}
	for detail, want := range map[string]string{
		"TG TARGET 12000 hit": "target", "TG SL 100": "stop", "TG RAISED STOP 110": "stop", "TG MANUAL STOP 1": "stop",
		"TG CALLER EXIT msg=1:3": "caller", "EOD flatten at 15:29:30 IST": "eod", "MANUAL EXIT": "manual", "something": "other",
	} {
		if o := svc.tgOutcome("1:2", "EXIT", detail, now); o.ExitKind != want {
			t.Errorf("%q: kind %q, want %q", detail, o.ExitKind, want)
		}
	}
}
