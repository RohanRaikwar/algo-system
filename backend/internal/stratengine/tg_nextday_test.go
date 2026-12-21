package stratengine

import (
	"context"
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
