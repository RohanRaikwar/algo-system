package tgsignal

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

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

// After a restart the dashboard's channels get today's open calls back,
// with TG_CHAT_IDS unset; adding a channel again does not double them.
func TestApplyChannelsReopensContexts(t *testing.T) {
	_, _, j := newTestHandler(t, nil)
	now := time.Now()
	if err := j.Record(Entry{ChatID: 42, MsgID: 1, SentAt: now, ReceivedAt: now, Text: realCall, Verdict: VerdictSent}); err != nil {
		t.Fatal(err)
	}
	if err := j.AddOutcome(42, 1, now.Format("15:04:05")+" ENTERED"); err != nil {
		t.Fatal(err)
	}
	cfg := Config{DefaultSLPct: 10}
	h2 := newHandler(cfg, nil, j, nil, nil)
	svc := &Service{cfg: cfg, h: h2, journal: j, chatsChanged: make(chan struct{}, 1)}
	list := func(ids ...int64) string {
		var l []model.TGChannel
		for _, id := range ids {
			l = append(l, model.TGChannel{ChatID: id, Title: fmt.Sprintf("CHANNEL %d", id)})
		}
		b, _ := json.Marshal(l)
		return string(b)
	}
	svc.applyChannels(list(42))
	tc, link := h2.ctxs.link(inMsg{ChatID: 42, MsgID: 9, Text: "Exit"}, now)
	if tc == nil || link != linkLatest || tc.call.MsgID != 1 || !h2.ctxs.isHeld(tc) {
		t.Fatalf("call not reopened: %+v %v", tc, link)
	}
	svc.applyChannels(list(7))
	svc.applyChannels(list(7, 42))
	if n := len(h2.ctxs.byChat[42]); n != 1 {
		t.Fatalf("%d contexts after adding the channel again", n)
	}
}
