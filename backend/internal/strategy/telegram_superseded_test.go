package strategy

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// supersededTG has call 1:9 (entry 120, stop 100) replaced by call 1:30
// (entry 130, stop 110) on the same contract.
func supersededTG(t *testing.T, waitActive bool) (*TelegramSignal, *[]string) {
	t.Helper()
	s := NewTelegramSignal("", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 30 * time.Minute, EntryCapPaise: 500, WaitActive: waitActive, CallTargets: true})
	var ev []string
	s.SetOnEvent(func(key, event, detail string) { ev = append(ev, key+" "+event) })
	newer := tgArm()
	newer.Call.MsgID, newer.Call.TriggerPaise, newer.Call.SLPaise = 30, 13000, 11000
	for _, a := range []TGArm{tgArm(), newer} {
		if _, err := s.Arm(a); err != nil {
			t.Fatal(err)
		}
	}
	return s, &ev
}

func replyTo(call int, a model.TGFollowUpAction, at time.Duration) model.TGFollowUp {
	return model.TGFollowUp{ChatID: 1, MsgID: 50, ReplyToMsgID: call, Action: a, ReceivedAt: tgT0.Add(at), SentAt: tgT0.Add(at)}
}

func TestTGSameContractSetsOldCallAside(t *testing.T) {
	s, ev := supersededTG(t, false)
	if a := s.Arms(); len(a) != 1 || a[0].Call.MsgID != 30 || !s.IsAside("1:9") {
		t.Fatalf("arms %+v", a)
	}
	if len(*ev) != 1 || (*ev)[0] != "1:9 SUPERSEDED" {
		t.Fatalf("events %q", *ev)
	}
	// Our price never buys the old call (entry 120), only the new one.
	if sig := s.OnTick(tgTick("45001", 12100, time.Second)); sig != nil {
		t.Fatal("bought at the replaced call's entry")
	}
	if sig := s.OnTick(tgTick("45001", 13000, 2*time.Second)); sig == nil || sig.CallKey != "1:30" {
		t.Fatalf("new call: %+v", sig)
	}
}

// The caller replies to the old call: it buys at its own levels, and the
// newer one is set aside in turn.
func TestTGReplyBringsReplacedCallBack(t *testing.T) {
	for _, wait := range []bool{false, true} {
		s, ev := supersededTG(t, wait)
		*ev = nil
		sig, res, err := s.FollowUp(replyTo(9, model.TGActivate, time.Minute))
		if err != nil || res != "ENTERED" && res != "ACTIVE" {
			t.Fatalf("wait=%v: %q %v", wait, res, err)
		}
		if sig == nil {
			sig = s.OnTick(tgTick("45001", 12100, 2*time.Minute))
		}
		if sig == nil || sig.CallKey != "1:9" || sig.EntryLimitPaise != 12500 || s.Position().SL != 10000 {
			t.Fatalf("wait=%v: signal %+v", wait, sig)
		}
		if got := strings.Join(*ev, ","); !strings.HasPrefix(got, "1:30 SUPERSEDED,1:9 ARMED,1:9 ACTIVE") {
			t.Fatalf("wait=%v: events %q", wait, got)
		}
	}
}

func TestTGReplacedCallStaysOut(t *testing.T) {
	t.Run("trade open", func(t *testing.T) {
		s, _ := supersededTG(t, false)
		s.OnTick(tgTick("45001", 13000, time.Second))
		if sig, _, err := s.FollowUp(replyTo(9, model.TGActivate, time.Minute)); sig != nil || err == nil || s.Position().Arm.Call.MsgID != 30 {
			t.Fatalf("%+v %v", sig, err)
		}
	})
	t.Run("window over", func(t *testing.T) {
		s, _ := supersededTG(t, false)
		if sig, _, err := s.FollowUp(replyTo(9, model.TGActivate, 31*time.Minute)); sig != nil || err == nil || s.IsAside("1:9") {
			t.Fatalf("%+v %v", sig, err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		s, ev := supersededTG(t, false)
		if _, res, err := s.FollowUp(replyTo(9, model.TGCancel, time.Minute)); err != nil || res != "DROPPED" || (*ev)[1] != "1:9 DROPPED" {
			t.Fatalf("%q %v %q", res, err, *ev)
		}
		if _, _, err := s.FollowUp(replyTo(9, model.TGActivate, 2*time.Minute)); err == nil || len(s.Arms()) != 1 {
			t.Fatal("cancelled call came back")
		}
	})
	t.Run("end of day", func(t *testing.T) {
		s, _ := supersededTG(t, false)
		s.ForceExitAll("EOD")
		if s.IsAside("1:9") {
			t.Fatal("kept over the end of the day")
		}
	})
	t.Run("not a reply", func(t *testing.T) {
		s, _ := supersededTG(t, false)
		if _, _, err := s.FollowUp(replyTo(0, model.TGActivate, time.Minute)); err == nil || !s.IsAside("1:9") {
			t.Fatal("a post naming no call woke it")
		}
	})
	t.Run("other follow-up", func(t *testing.T) {
		s, _ := supersededTG(t, false)
		f := replyTo(9, model.TGSetTargets, time.Minute)
		f.Targets = []int64{15000}
		if _, _, err := s.FollowUp(f); err == nil || !s.IsAside("1:9") {
			t.Fatal("targets woke a replaced call")
		}
	})
}

// An edit of a replaced call changes its levels; it still needs the reply.
func TestTGEditOfReplacedCallStaysAside(t *testing.T) {
	s, _ := supersededTG(t, false)
	ed := tgArm()
	ed.Call.Edited, ed.Call.TriggerPaise = true, 12200
	if res, err := s.Arm(ed); err != nil || res != TGSuperseded {
		t.Fatalf("%q %v", res, err)
	}
	if a := s.Arms(); len(a) != 1 || a[0].Call.MsgID != 30 {
		t.Fatalf("arms %+v", a)
	}
	if sig, _, err := s.FollowUp(replyTo(9, model.TGActivate, time.Minute)); err != nil || (sig != nil && sig.EntryLimitPaise != 12700) {
		t.Fatalf("%+v %v", sig, err)
	}
}

func TestTGAsideRestored(t *testing.T) {
	s, _ := supersededTG(t, true)
	r := NewTelegramSignal("", 65, TelegramSignalConfig{ArmFor: 30 * time.Minute, EntryCapPaise: 500, WaitActive: true})
	r.RestoreArms(s.Arms(), tgT0.Add(time.Minute))
	r.RestoreAside(s.Aside(), tgT0.Add(time.Minute))
	if _, _, err := r.FollowUp(replyTo(9, model.TGActivate, 2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	r = NewTelegramSignal("", 65, TelegramSignalConfig{ArmFor: 30 * time.Minute})
	r.RestoreAside(s.Aside(), tgT0.Add(time.Hour))
	if r.IsAside("1:9") {
		t.Fatal("restored after its window")
	}
}
