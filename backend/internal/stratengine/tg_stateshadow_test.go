package stratengine

import (
	"context"
	"testing"
	"time"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

func shadowService(t *testing.T) (*Service, *strategy.TelegramSignal, *[]model.TGStateDiff, time.Time) {
	svc, tg, _, now := pastService(t, true, func() ([]int64, error) { return nil, nil })
	svc.cfg.TGPastCheck = false
	tg.SetOnEvent(func(key, event, detail string) { svc.queueTGOutcome(time.Now(), key, event, detail) })
	var got []model.TGStateDiff
	svc.tgStates.report = func(d model.TGStateDiff) { got = append(got, d) }
	if _, err := svc.armTGSignal(context.Background(), tgCall(now), now); err != nil {
		t.Fatal(err)
	}
	return svc, tg, &got, now
}

func passes(svc *Service, n int) {
	for range n {
		svc.checkTGStates(time.Now())
	}
}

// A normal call: events and the strategy agree at every step.
func TestStateShadowAgrees(t *testing.T) {
	svc, tg, got, now := shadowService(t)
	passes(svc, 2)
	tg.OnTick(pastTick(12000, now))
	if _, _, err := tg.FollowUp(activeMsg(now, 3)); err != nil {
		t.Fatal(err)
	}
	passes(svc, 2)
	tg.FillEntry(strategy.SideCall, 12000)
	svc.queueTGOutcome(time.Now(), "1:2", "FILLED", "")
	passes(svc, 2)
	tg.ForceExitAll("EOD")
	passes(svc, 2)
	if len(*got) != 0 {
		t.Fatalf("diffs %+v", *got)
	}
}

// A REFUSED reported for a call the strategy still has armed (as refused
// edits did). Reported once, after two passes.
func TestStateShadowRefusedEditStillArmed(t *testing.T) {
	svc, tg, got, _ := shadowService(t)
	svc.publishTGOutcome(context.Background(), "1:2", "REFUSED", "channel paused")
	passes(svc, 1)
	if len(*got) != 0 {
		t.Fatal("reported on the first pass: the state may still be moving")
	}
	passes(svc, 3)
	if len(*got) != 1 || (*got)[0].Have != "waiting" || (*got)[0].Want != "closed" {
		t.Fatalf("diffs %+v", *got)
	}
	if len(tg.Arms()) != 1 {
		t.Fatal("the check changed the strategy")
	}
}

// Another call on the same contract takes the first one's place: the first
// one ends with an event.
func TestStateShadowReplacedByOtherCall(t *testing.T) {
	svc, _, got, now := shadowService(t)
	c := tgCall(now)
	c.MsgID = 9
	if _, err := svc.armTGSignal(context.Background(), c, now); err != nil {
		t.Fatal(err)
	}
	passes(svc, 2)
	if len(*got) != 0 {
		t.Fatalf("diffs %+v", *got)
	}
}

// Calls restored after a restart are known without events.
func TestStateShadowSeed(t *testing.T) {
	svc, tg, got, _ := shadowService(t)
	svc.tgStates.calls = nil
	svc.seedTGStates(tg)
	passes(svc, 2)
	if len(*got) != 0 {
		t.Fatalf("diffs %+v", *got)
	}
}
