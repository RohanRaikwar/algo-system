package stratengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// A BTST / "for tomorrow" call is parked, not armed today.
func TestArmTGSignal_ParksNextDay(t *testing.T) {
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST) // Tuesday, market open
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	var parked []model.TGSignal
	svc.parkHook = func(c model.TGSignal) error { parked = append(parked, c); return nil }

	call := tgCall(now)
	call.ForNextDay = true
	svc.tgBTST = map[int64]bool{call.ChatID: true} // channel opted in to BTST
	res, err := svc.armTGSignal(context.Background(), call, now)
	if err != nil || res != strategy.TGParked {
		t.Fatalf("parked call: res=%q err=%v, want TGParked", res, err)
	}
	if len(parked) != 1 {
		t.Fatalf("stored %d parked calls, want 1", len(parked))
	}
	if n := len(svc.tgByName(strategy.TelegramSignalName).Arms()); n != 0 {
		t.Fatalf("armed %d today, want 0 (parked for tomorrow)", n)
	}
}

// A next-day call on a channel that has not opted in to BTST is refused,
// not parked (default off).
func TestArmTGSignal_BTSTOffRefuses(t *testing.T) {
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST)
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	var parked []model.TGSignal
	svc.parkHook = func(c model.TGSignal) error { parked = append(parked, c); return nil }

	call := tgCall(now)
	call.ForNextDay = true // svc.tgBTST is nil: channel did not opt in
	res, err := svc.armTGSignal(context.Background(), call, now)
	if err == nil {
		t.Fatalf("BTST off: res=%q, want a refusal error", res)
	}
	if len(parked) != 0 {
		t.Fatalf("BTST off: parked %d calls, want 0", len(parked))
	}
}

// armParked arms a fresh parked call at the next open and drops a stale one.
func TestArmParked(t *testing.T) {
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST)
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})

	fresh := tgCall(now)
	fresh.ForNextDay = true
	fresh.ReceivedAt = now.Add(-20 * time.Hour) // posted yesterday
	stale := tgCall(now)
	stale.MsgID = 3
	stale.ForNextDay = true
	stale.ReceivedAt = now.Add(-4 * 24 * time.Hour) // past parkMaxAge

	svc.armParked(context.Background(), now, []model.TGSignal{fresh, stale})

	arms := svc.tgByName(strategy.TelegramSignalName).Arms()
	if len(arms) != 1 {
		t.Fatalf("armed %d, want 1 (fresh only, stale dropped)", len(arms))
	}
	if arms[0].Call.ForNextDay {
		t.Fatal("armed call still flagged ForNextDay (would re-park)")
	}
}

// The caller cancels a parked call: it is gone and never arms at the open.
func TestCancelDropsParkedCall(t *testing.T) {
	now := time.Date(2026, 10, 27, 14, 0, 0, 0, markethours.IST)
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	stop := parkRedis(t, svc)
	var events []string
	svc.tgOutcomeHook = func(key, event, _ string) { events = append(events, key+" "+event) }
	svc.tgBTST = map[int64]bool{1: true}
	ctx := context.Background()
	for _, id := range []int{2, 5} {
		call := tgCall(now)
		call.MsgID, call.ForNextDay = id, true
		if _, err := svc.armTGSignal(ctx, call, now); err != nil {
			t.Fatal(err)
		}
	}
	at := now.Add(time.Hour)
	f := model.TGFollowUp{ChatID: 1, MsgID: 9, ReplyToMsgID: 2, Action: model.TGMoveSL, NewSLPaise: 11000, ReceivedAt: at}
	svc.applyTGFollowUp(ctx, f, at)
	if n := len(svc.loadNextDay(ctx)); n != 2 {
		t.Fatalf("a stop move removed a parked call: %d left", n)
	}
	f.Action, f.NewSLPaise = model.TGCancel, 0
	f.ReceivedAt = at.Add(-24 * time.Hour)
	svc.applyTGFollowUp(ctx, f, at)
	if n := len(svc.loadNextDay(ctx)); n != 2 {
		t.Fatalf("yesterday's cancel applied: %d left", n)
	}
	events = nil
	f.ReceivedAt = at
	svc.applyTGFollowUp(ctx, f, at)
	if left := svc.loadNextDay(ctx); len(left) != 1 || left[0].MsgID != 5 {
		t.Fatalf("parked after the cancel: %+v", left)
	}
	if len(events) != 1 || events[0] != "1:2 DROPPED" {
		t.Fatalf("events %v", events)
	}
	svc.armParkedCalls(ctx, time.Date(2026, 10, 28, 9, 15, 1, 0, markethours.IST))
	if arms := svc.tgForChat(1).Arms(); len(arms) != 1 || arms[0].Call.MsgID != 5 {
		t.Fatalf("armed at the open: %+v", arms)
	}

	// Redis away: the cancel is reported as not applied, never as done.
	stop()
	f.ReplyToMsgID = 77
	if _, res, err := svc.tgFollowUp(f, at); err == nil || res != "" || !strings.Contains(err.Error(), "parked") {
		t.Fatalf("cancel without Redis: %q %v", res, err)
	}
}
