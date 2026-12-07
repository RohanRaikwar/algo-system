package tgsignal

import (
	"encoding/json"
	"testing"

	"trading-systemv1/internal/model"
)

func TestEnvChannels(t *testing.T) {
	t.Setenv("STRAT_TG_CHANNELS", "2304028783=TG_HIMANSHU,-1004370794640=tg_tci")
	t.Setenv("STRAT_TG_WAIT_ACTIVE", "TELEGRAM_SIGNAL,TG_HIMANSHU")
	got := envChannels([]int64{2304028783, 4370794640, 99}, nil)
	want := []model.TGChannel{
		{ChatID: 2304028783, Strategy: "TG_HIMANSHU", WaitActive: true},
		{ChatID: 4370794640, Strategy: "TG_TCI"},
		{ChatID: 99, Strategy: "TG_99", WaitActive: true}, // unnamed chats traded as TELEGRAM_SIGNAL: its wait setting
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: got %+v want %+v", i, got[i], want[i])
		}
	}
}

func TestApplyChannelsFollowsList(t *testing.T) {
	h, _, _ := newTestHandler(t, nil)
	svc := &Service{h: h, status: newStatusTracker(Config{ChatIDs: []int64{42}}), chatsChanged: make(chan struct{}, 1)}
	b, _ := json.Marshal([]model.TGChannel{{ChatID: 7, Title: "TRADER HIMANSHU"}, {ChatID: 9, Strategy: "TG_X", Paused: true}})
	svc.applyChannels(string(b))
	if h.chats.has(42) || !h.chats.has(7) || !h.chats.has(9) {
		t.Fatalf("followed %v", h.chats.ids())
	}
	select {
	case <-svc.chatsChanged:
	default:
		t.Fatal("poller not told to restart")
	}
	if st := svc.status.snapshot(tNow); len(st.Telegram.Chats) != 2 {
		t.Fatalf("status chats %v", st.Telegram.Chats)
	}
	// An invalid list is refused; the followed chats stay.
	svc.applyChannels(`[{"chat_id":7,"strategy":"BAD"}]`)
	if !h.chats.has(9) {
		t.Fatal("invalid list applied")
	}
	// The same chats again: no restart.
	svc.applyChannels(string(b))
	select {
	case <-svc.chatsChanged:
		t.Fatal("restart for an unchanged list")
	default:
	}
}

// The vision switch alone (same chats) takes effect, with no poll restart.
func TestApplyChannelsVisionToggle(t *testing.T) {
	h, _, _ := newTestHandler(t, nil)
	svc := &Service{h: h, status: newStatusTracker(Config{}), chatsChanged: make(chan struct{}, 1)}
	b, _ := json.Marshal([]model.TGChannel{{ChatID: 7, Strategy: "TG_A"}, {ChatID: 9, Strategy: "TG_B"}})
	svc.applyChannels(string(b))
	<-svc.chatsChanged
	if h.chats.isVision(9) {
		t.Fatal("vision before the switch")
	}
	b, _ = json.Marshal([]model.TGChannel{{ChatID: 7, Strategy: "TG_A"}, {ChatID: 9, Strategy: "TG_B", Vision: true}})
	svc.applyChannels(string(b))
	if !h.chats.isVision(9) || h.chats.isVision(7) {
		t.Fatalf("vision chats %v", h.chats.visionIDs())
	}
	select {
	case <-svc.chatsChanged:
		t.Fatal("poll restarted for a vision switch")
	default:
	}
}
