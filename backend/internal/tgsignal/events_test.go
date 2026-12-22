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
	}
}
