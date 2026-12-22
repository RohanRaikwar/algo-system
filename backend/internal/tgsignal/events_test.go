package tgsignal

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Calls and follow-ups share one stream in the order they were sent, and
// the old streams are still written.
func TestEventsShareOneStream(t *testing.T) {
	ctx := context.Background()
	h, _, _ := newTestHandler(t, nil)
	svc := &Service{h: h, rdb: ownRedis(t)}
	svc.out = newOutbox(svc.sendItem, func(outItem, string, bool) {})
	now := time.Now()
	call := model.TGSignal{ChatID: 42, MsgID: 1, Underlying: "NIFTY", Text: "a <b> & c", ReceivedAt: now}
	fu := model.TGFollowUp{ChatID: 42, MsgID: 2, ReplyToMsgID: 1, Action: model.TGCancel, ReceivedAt: now}
	if err := svc.publishCall(call); err != nil {
		t.Fatal(err)
	}
	if err := svc.publishFollowUp(fu); err != nil {
		t.Fatal(err)
	}
	msgs, err := svc.rdb.XRange(ctx, model.TGEventStream, "-", "+").Result()
	if err != nil || len(msgs) != 2 {
		t.Fatalf("events %v %v", msgs, err)
	}
	for i, want := range []struct{ typ, key, old string }{
		{model.TGEventCall, "42:1", model.TGSignalStream}, {model.TGEventFollowUp, "42:2", model.TGFollowUpStream},
	} {
		var e model.TGEvent
		if err := json.Unmarshal([]byte(msgs[i].Values["p"].(string)), &e); err != nil {
			t.Fatal(err)
		}
		if e.V != model.TGEventVersion || e.Type != want.typ || e.Key != want.key {
			t.Fatalf("event %d: %+v", i, e)
		}
		old := svc.rdb.XRange(ctx, want.old, "-", "+").Val()
		if len(old) != 1 || old[0].Values["p"] != string(e.Data) {
			t.Fatalf("old stream %v, event data %s", old, e.Data)
		}
		// A send that timed out but did arrive is not written twice.
		channel := map[string]string{model.TGSignalStream: model.TGSignalChannel, model.TGFollowUpStream: model.TGFollowUpChannel}[want.old]
		it := outItem{channel: channel, stream: want.old, payload: []byte(old[0].Values["p"].(string)), chat: 42, msgID: i + 1}
		if err := svc.sendItem(ctx, it, true); err != nil {
			t.Fatal(err)
		}
	}
	if n := svc.rdb.XLen(ctx, model.TGEventStream).Val(); n != 2 {
		t.Fatalf("%d events after a resend", n)
	}
}

// A late exit waits for Redis only as long as it may still sell.
func TestLateExitExpiresWithItsLimit(t *testing.T) {
	var got outItem
	svc := &Service{}
	svc.out = newOutbox(func(_ context.Context, it outItem, _ bool) error { got = it; return nil }, nil)
	until := time.Now().Add(time.Minute)
	_ = svc.publishFollowUp(model.TGFollowUp{ChatID: 42, MsgID: 2, ReplyToMsgID: 1, Action: model.TGExit, ReceivedAt: time.Now(), LateUntil: until})
	if !got.expires.Equal(until) {
		t.Fatalf("expires %v, want %v", got.expires, until)
	}
}
