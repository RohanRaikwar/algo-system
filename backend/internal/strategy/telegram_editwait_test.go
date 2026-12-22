package strategy

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Buy on price: the caller said "Wait for price", then edited the call. The
// edit takes the new levels and still waits for the caller's Active.
func TestTGEditKeepsWaitForActive(t *testing.T) {
	s := newTG(t)
	c := tgArm().Call
	if _, _, err := s.FollowUp(model.TGFollowUp{ChatID: c.ChatID, MsgID: 20, ReplyToMsgID: c.MsgID, Action: model.TGWaitPrice, ReceivedAt: tgT0}); err != nil {
		t.Fatal(err)
	}
	ed := tgArm()
	ed.Call.Edited, ed.Call.TriggerPaise = true, 12500
	if res, err := s.Arm(ed); err != nil || res != TGReplaced {
		t.Fatalf("edit: %q %v", res, err)
	}
	s.OnTick(tgTick("45001", 12400, time.Second))
	if sig := s.OnTick(tgTick("45001", 12600, 2*time.Second)); sig != nil {
		t.Fatal("bought on price; the caller has not said Active")
	}
	if a := s.Arms(); len(a) != 1 || a[0].Call.TriggerPaise != 12500 {
		t.Fatalf("arms %+v", a)
	}
}
