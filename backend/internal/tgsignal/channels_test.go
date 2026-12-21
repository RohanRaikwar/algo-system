package tgsignal

import (
	"encoding/json"
	"testing"

	"trading-systemv1/internal/model"
)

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
