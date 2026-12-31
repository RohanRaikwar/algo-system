package stratengine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// editService has call 1:2 (entry 120, stop 100) waiting for the caller.
func editService(t *testing.T) (*Service, *strategy.TelegramSignal, *outcomeLog, model.TGSignal) {
	svc, tg, log, now := pastService(t, true, func() ([]int64, error) { return nil, nil })
	svc.cfg.TGPastCheck = false
	svc.clock = func() time.Time { return now }
	tg.SetOnEvent(func(_, event, detail string) { log.add("", event, detail) })
	c := tgCall(now)
	send(t, svc, c)
	c.Edited, c.TriggerPaise, c.SLPaise = true, 13000, 11500
	return svc, tg, log, c
}

func send(t *testing.T, svc *Service, c model.TGSignal) {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	svc.onTGSignal(context.Background(), string(b))
}

func wantLevels(t *testing.T, tg *strategy.TelegramSignal, log *outcomeLog, entry, sl int64) {
	t.Helper()
	arms := tg.Arms()
	if len(arms) != 1 || arms[0].Call.TriggerPaise != entry || arms[0].Call.SLPaise != sl {
		t.Fatalf("arms %+v, want entry %d stop %d", arms, entry, sl)
	}
	if log.count("REFUSED") != 0 || log.count("REPLACED") != 1 {
		t.Fatalf("outcomes %q", log.ev)
	}
}

// The caller edits a call we still wait on: it takes the new levels, also
// on a paused channel and when the edit is read late.
func TestEditOfWaitingCallApplied(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		svc, tg, log, c := editService(t)
		send(t, svc, c)
		wantLevels(t, tg, log, 13000, 11500)
	})
	t.Run("paused channel", func(t *testing.T) {
		svc, tg, log, c := editService(t)
		svc.tgPaused = map[int64]bool{1: true}
		send(t, svc, c)
		wantLevels(t, tg, log, 13000, 11500)
		// A new call of the paused channel is still refused.
		c.MsgID, c.Edited = 9, false
		send(t, svc, c)
		if len(tg.Arms()) != 1 || log.count("REFUSED") != 1 {
			t.Fatalf("new call on a paused channel: %q", log.ev)
		}
	})
	t.Run("read late", func(t *testing.T) {
		svc, tg, log, c := editService(t)
		c.ReceivedAt = c.ReceivedAt.Add(-5 * time.Minute)
		send(t, svc, c)
		wantLevels(t, tg, log, 13000, 11500)
	})
}

// An edit nothing can be armed from (no such contract) drops the call: its
// old levels are not the caller's any more and must not buy.
func TestUnusableEditDropsWaitingCall(t *testing.T) {
	svc, tg, log, c := editService(t)
	c.Strike = 24550
	send(t, svc, c)
	if len(tg.Arms()) != 0 || log.count("DROPPED") != 1 || log.count("REFUSED") != 0 {
		t.Fatalf("arms %d, outcomes %q", len(tg.Arms()), log.ev)
	}
}

// Edited to "for tomorrow": parked, and no longer bought today.
func TestEditToNextDayLeavesToday(t *testing.T) {
	svc, tg, log, c := editService(t)
	svc.tgBTST = map[int64]bool{1: true}
	parked := 0
	svc.parkHook = func(model.TGSignal) error { parked++; return nil }
	c.ForNextDay = true
	send(t, svc, c)
	if parked != 1 || len(tg.Arms()) != 0 || log.count("PARKED") != 1 || log.count("DROPPED") != 0 {
		t.Fatalf("parked %d arms %d outcomes %q", parked, len(tg.Arms()), log.ev)
	}
}

// An edit of a held call that cannot be used leaves the trade alone and is
// not reported as a refusal, which would close the call in tgsignal.
func TestEditOfHeldCallIsNoRefusal(t *testing.T) {
	svc, tg, log, c := editService(t)
	tg.OnTick(pastTick(12000, c.ReceivedAt))
	if _, _, err := tg.FollowUp(activeMsg(c.ReceivedAt, 3)); err != nil {
		t.Fatal(err)
	}
	tg.FillEntry(strategy.SideCall, 12000)
	for _, change := range []func(*model.TGSignal){
		func(c *model.TGSignal) { c.ReceivedAt = c.ReceivedAt.Add(-5 * time.Minute) },
		func(c *model.TGSignal) { c.Strike = 24550 },
		func(c *model.TGSignal) { c.ForNextDay = true },
	} {
		e := c
		change(&e)
		send(t, svc, e)
	}
	if p := tg.Position(); p == nil || p.SL != 10000 {
		t.Fatalf("position %+v", p)
	}
	if log.count("REFUSED") != 0 || log.count("PARKED") != 0 || log.count("EDIT_IGNORED") != 3 {
		t.Fatalf("outcomes %q", log.ev)
	}
}

// A newer call on the same contract replaces a waiting one; the caller's
// reply brings it back and its contract is subscribed again.
func TestReplacedCallBackOnReply(t *testing.T) {
	svc, tg, log, c := editService(t)
	c.MsgID, c.Edited = 9, false
	send(t, svc, c)
	if log.count("SUPERSEDED") != 1 || len(tg.Arms()) != 1 || !tg.IsAside("1:2") {
		t.Fatalf("outcomes %q", log.ev)
	}
	var subs []string
	svc.subscribeHook = func(tokens []string) { subs = append(subs, tokens...) }
	f := activeMsg(c.ReceivedAt, 12)
	f.ReplyToMsgID = 2
	svc.applyTGFollowUp(context.Background(), f, c.ReceivedAt)
	tg.OnTick(pastTick(12000, c.ReceivedAt)) // subscribed again: its first price buys
	if p := tg.Position(); p == nil || p.Arm.Call.MsgID != 2 || p.SL != 10000 {
		t.Fatalf("position %+v, outcomes %q", p, log.ev)
	}
	if len(subs) != 1 || subs[0] != tg.Position().Arm.FNOToken {
		t.Fatalf("subscribed %q", subs)
	}
}

// stratengine restarts between the replacement and the caller's reply.
func TestReplacedCallSurvivesRestart(t *testing.T) {
	svc, tg, _, c := editService(t)
	parkRedis(t, svc)
	now := time.Now()
	old, newer := tg.Arms()[0], tg.Arms()[0]
	old.ArmedAt, newer.ArmedAt = now, now
	newer.Call.MsgID = 9
	tg.RemoveWaiting("1:2", "")
	for _, a := range []strategy.TGArm{old, newer} {
		if _, err := tg.Arm(a); err != nil {
			t.Fatal(err)
		}
	}
	svc.saveTGArms(context.Background(), tg.Name())

	next, tg2, log, _ := editService(t)
	next.redisWriter = svc.redisWriter
	tg2.RemoveWaiting("1:2", "")
	next.restoreTGPositionOf(context.Background(), tg2)
	if a := tg2.Arms(); len(a) != 1 || a[0].Call.MsgID != 9 || !tg2.IsAside("1:2") {
		t.Fatalf("restored arms %+v, aside %v", a, tg2.IsAside("1:2"))
	}
	f := activeMsg(c.ReceivedAt, 12)
	next.applyTGFollowUp(context.Background(), f, c.ReceivedAt)
	tg2.OnTick(pastTick(12000, c.ReceivedAt))
	if p := tg2.Position(); p == nil || p.Arm.Call.MsgID != 2 {
		t.Fatalf("position %+v, outcomes %q", p, log.ev)
	}
}

// A call that waits for the caller's price is saved with it, and its tick
// at that price buys.
func TestPricedActiveSaved(t *testing.T) {
	svc, tg, _, c := editService(t)
	parkRedis(t, svc)
	name := tg.Name()
	tg.SetOnEvent(func(key, event, detail string) { svc.publishTGOutcomeAsync(name, key, event, detail) })
	tg.OnTick(pastTick(9000, c.ReceivedAt))
	f := activeMsg(c.ReceivedAt, 12)
	f.ConfirmPricePaise = c.TriggerPaise
	svc.applyTGFollowUp(context.Background(), f, c.ReceivedAt)
	deadline := time.Now().Add(2 * time.Second)
	for {
		raw, _ := svc.redisWriter.Client().Get(context.Background(), model.TGArmsKeyFor(name)).Result()
		if strings.Contains(raw, `"buy_at":13000`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("saved calls %q", raw)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
