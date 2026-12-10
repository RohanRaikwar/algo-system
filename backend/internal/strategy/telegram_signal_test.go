package strategy

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

var tgT0 = time.Date(2026, 10, 26, 4, 0, 0, 0, time.UTC)

func tgArm() TGArm {
	return TGArm{
		Call: model.TGSignal{ChatID: 1, MsgID: 9, Underlying: "NIFTY", Strike: 24500, OptionType: "CE",
			TriggerPaise: 12000, SLPaise: 10000, Targets: []int64{14000, 16000}},
		IndexToken: "99926000", IndexExchange: "NSE",
		FNOExchange: "NFO", FNOToken: "45001", FNOSymbol: "NIFTY28OCT2624500CE", ArmedAt: tgT0,
	}
}

func tgTick(token string, price int64, at time.Duration) model.Tick {
	return model.Tick{Exchange: "NFO", Token: token, Price: price, EventTS: tgT0.Add(at)}
}

func newTG(t *testing.T) *TelegramSignal {
	s := NewTelegramSignal("", 65, TelegramSignalConfig{TargetPct: 40, MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 30 * time.Minute})
	if _, err := s.Arm(tgArm()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTGEntryOnTriggerThenTarget(t *testing.T) {
	s := newTG(t)
	if sig := s.OnTick(tgTick("45001", 11900, time.Minute)); sig != nil {
		t.Fatalf("entered below trigger: %+v", sig)
	}
	if sig := s.OnTick(tgTick("99999", 13000, time.Minute)); sig != nil {
		t.Fatal("other contract triggered")
	}
	sig := s.OnTick(tgTick("45001", 12100, 2*time.Minute))
	if sig == nil || sig.Action != ActionBuy || sig.Side != SideCall || sig.FNOToken != "45001" ||
		sig.Strike != 24500 || sig.Token != "99926000" || sig.Price != 12100 {
		t.Fatalf("entry %+v", sig)
	}
	if p := s.Position(); p == nil || p.Target != 16940 || p.SL != 10000 {
		t.Fatalf("position %+v", p)
	}
	if _, err := s.Arm(tgArm()); err == nil {
		t.Fatal("armed while holding")
	}
	// The caller's 160 target is not ours.
	if sig := s.OnTick(tgTick("45001", 16000, 3*time.Minute)); sig != nil {
		t.Fatalf("exited at caller target: %+v", sig)
	}
	sig = s.OnTick(tgTick("45001", 17000, 4*time.Minute))
	if sig == nil || sig.Action != ActionExit || !strings.HasPrefix(sig.Reason, "TG TARGET") || sig.EntryFNOPrice != 12100 {
		t.Fatalf("target exit %+v", sig)
	}
	if s.Position() != nil {
		t.Fatal("position kept after exit")
	}
}

func TestTGStopLoss(t *testing.T) {
	s := newTG(t)
	s.OnTick(tgTick("45001", 12000, time.Minute))
	sig := s.OnTick(tgTick("45001", 10000, 2*time.Minute))
	if sig == nil || sig.Action != ActionExit || !strings.HasPrefix(sig.Reason, "TG SL") {
		t.Fatalf("sl exit %+v", sig)
	}
}

func TestTGChaseCapAndStopBeforeTrigger(t *testing.T) {
	s := newTG(t)
	if sig := s.OnTick(tgTick("45001", 12700, time.Minute)); sig != nil { // > 126
		t.Fatalf("chased: %+v", sig)
	}
	if len(s.Arms()) != 0 {
		t.Fatal("missed call still armed")
	}

}

// Buy on price: a touch of the stop before entry is reported once and the
// call waits for its entry (Dec 9 SENSEX #5925 was dropped at the stop).
func TestTGBuyOnPriceStopTouchKeepsCall(t *testing.T) {
	s := newTG(t)
	var events []string
	s.SetOnEvent(func(_ string, ev, _ string) { events = append(events, ev) })
	dropped := false
	s.SetOnDrop(func(TGArm, string) { dropped = true })
	s.OnTick(tgTick("45001", 11000, time.Minute))
	s.OnTick(tgTick("45001", 9900, 2*time.Minute))
	s.OnTick(tgTick("45001", 9800, 3*time.Minute))
	if dropped || len(s.Arms()) != 1 {
		t.Fatal("call dropped at its stop before entry")
	}
	n := 0
	for _, e := range events {
		if e == TGAtStopWaiting {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("AT_STOP_WAITING %d times, events %v", n, events)
	}
	sig := s.OnTick(tgTick("45001", 12000, 4*time.Minute))
	if sig == nil || sig.Action != ActionBuy {
		t.Fatalf("no entry at the trigger after a stop touch: %+v", sig)
	}
}

func TestTGExpiryAndCancel(t *testing.T) {
	s := newTG(t)
	if sig := s.OnTick(tgTick("45001", 12100, 31*time.Minute)); sig != nil {
		t.Fatalf("expired call entered: %+v", sig)
	}

	s = newTG(t)
	s.OnTick(tgTick("45001", 12100, time.Minute))
	s.CancelEntry(SideCall, "market closed")
	if s.Position() != nil {
		t.Fatal("cancelled entry still held")
	}
}

func TestTGForceExitAndRestore(t *testing.T) {
	s := newTG(t)
	s.OnTick(tgTick("45001", 12100, time.Minute))
	p := *s.Position()
	sigs := s.ForceExitAll("EOD")
	if len(sigs) != 1 || sigs[0].Action != ActionExit || s.Position() != nil {
		t.Fatalf("force exit %+v", sigs)
	}
	s.Restore(p)
	if sig := s.ExitRequested(SideCall, "NFO:45001", "MANUAL EXIT"); sig == nil {
		t.Fatal("restored position not exitable")
	}
}

func tgFollow(reply int, action model.TGFollowUpAction, sl int64) model.TGFollowUp {
	return model.TGFollowUp{ChatID: 1, MsgID: 50, ReplyToMsgID: reply, Action: action, NewSLPaise: sl}
}

func TestTGFollowUpExitOnlyForLinkedCall(t *testing.T) {
	s := newTG(t)
	s.OnTick(tgTick("45001", 12100, time.Minute))

	// A reply to another message never touches our trade.
	if sig, _, err := s.FollowUp(tgFollow(8, model.TGExit, 0)); sig != nil || err == nil || !strings.Contains(err.Error(), "UNLINKED") {
		t.Fatalf("other reply: %+v %v", sig, err)
	}
	// Not a reply, no strike named: ambiguous, ignored.
	if sig, _, err := s.FollowUp(tgFollow(0, model.TGExit, 0)); sig != nil || err == nil {
		t.Fatalf("non-reply: %+v %v", sig, err)
	}
	sig, res, err := s.FollowUp(tgFollow(9, model.TGSLHit, 0))
	if err != nil || res != "EXIT" || sig == nil || sig.Action != ActionExit || !strings.Contains(sig.Reason, "TG CALLER SL_HIT") {
		t.Fatalf("linked exit: %+v %s %v", sig, res, err)
	}
	if s.Position() != nil {
		t.Fatal("position kept")
	}
}

func TestTGFollowUpNonReplyNamingStrike(t *testing.T) {
	s := newTG(t)
	s.OnTick(tgTick("45001", 12100, time.Minute))
	f := tgFollow(0, model.TGExit, 0)
	f.Strike, f.OptionType = 24500, "PE"
	if _, _, err := s.FollowUp(f); err == nil {
		t.Fatal("wrong option type accepted")
	}
	f.OptionType = "CE"
	if sig, _, err := s.FollowUp(f); err != nil || sig == nil {
		t.Fatalf("named strike: %+v %v", sig, err)
	}
}

func TestTGFollowUpMoveSLOnlyUp(t *testing.T) {
	s := newTG(t)
	s.OnTick(tgTick("45001", 12100, time.Minute))
	s.OnTick(tgTick("45001", 13000, 2*time.Minute))
	if _, _, err := s.FollowUp(tgFollow(9, model.TGMoveSL, 9000)); err == nil {
		t.Fatal("stop lowered")
	}
	if _, _, err := s.FollowUp(tgFollow(9, model.TGMoveSL, 13500)); err == nil {
		t.Fatal("stop above premium accepted")
	}
	if _, res, err := s.FollowUp(tgFollow(9, model.TGMoveSL, 12000)); err != nil || res != TGSLRaised {
		t.Fatalf("SL cost: %s %v", res, err)
	}
	if sig := s.OnTick(tgTick("45001", 11950, 3*time.Minute)); sig == nil || !strings.HasPrefix(sig.Reason, "TG RAISED STOP") {
		t.Fatalf("raised stop did not exit: %+v", sig)
	}
}

func TestTGFollowUpBeforeEntry(t *testing.T) {
	s := newTG(t)
	if _, res, err := s.FollowUp(tgFollow(9, model.TGMoveSL, 11000)); err != nil || res != TGSLRaised || s.Arms()[0].Call.SLPaise != 11000 {
		t.Fatalf("waiting move: %s %v", res, err)
	}
	if sig, res, err := s.FollowUp(tgFollow(9, model.TGCancel, 0)); sig != nil || err != nil || res != "DROPPED" || len(s.Arms()) != 0 {
		t.Fatalf("cancel: %+v %s %v", sig, res, err)
	}
}

func TestTGEditsAndPriceGap(t *testing.T) {
	s := newTG(t)
	// Edit before entry replaces the waiting call (same message).
	ed := tgArm()
	ed.Call.Edited, ed.Call.TriggerPaise, ed.Call.SLPaise = true, 12500, 11000
	ed.Call.Targets = nil
	if res, err := s.Arm(ed); err != nil || res != TGReplaced || s.Arms()[0].Call.TriggerPaise != 12500 {
		t.Fatalf("edit before entry: %s %v %+v", res, err, s.Arms())
	}
	s.OnTick(tgTick("45001", 12600, time.Minute))
	// Edit after entry: a lower stop is refused, a higher one applies.
	ed.Call.SLPaise = 10500
	if res, _ := s.Arm(ed); res != TGEditIgnored {
		t.Fatalf("lower stop edit: %s", res)
	}
	ed.Call.SLPaise = 11500
	if res, err := s.Arm(ed); err != nil || res != TGSLRaised || s.Position().SL != 11500 {
		t.Fatalf("higher stop edit: %s %v", res, err)
	}

	// First premium far from the entry: misread call, dropped.
	g := newTG(t)
	g.OnTick(tgTick("45001", 30000, time.Minute))
	if len(g.Arms()) != 0 {
		t.Fatal("call kept with premium 2.5x its entry")
	}
}

func TestTGEvents(t *testing.T) {
	s := newTG(t)
	var got []string
	s.SetOnEvent(func(k, e, _ string) { got = append(got, k+" "+e) })
	s.OnTick(tgTick("45001", 12100, time.Minute))
	s.OnTick(tgTick("45001", 9000, 2*time.Minute))
	// Bought on price and stopped before any Active: armed again for it.
	if strings.Join(got, ",") != "1:9 FIRST_TICK,1:9 ENTERED,1:9 EXIT,1:9 ARMED" {
		t.Fatalf("events %v", got)
	}
}

// The 22800 PE call: entry 172, SL 166, T1 184, T2 194. No caller exit.
func ladderTG(t *testing.T, targets []int64) *TelegramSignal {
	s := NewTelegramSignal("", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, LadderTrailPct: 10, ArmFor: 30 * time.Minute})
	a := tgArm()
	a.Call.TriggerPaise, a.Call.SLPaise, a.Call.Targets = 17200, 16600, targets
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	if sig := s.OnTick(tgTick("45001", 17200, time.Minute)); sig == nil || sig.Action != ActionBuy {
		t.Fatalf("no entry: %+v", sig)
	}
	return s
}

func TestTGLadder(t *testing.T) {
	s := ladderTG(t, []int64{18400, 19400})
	steps := []struct {
		price, stop int64
	}{
		{18000, 16600}, // below T1: call's SL
		{18400, 17200}, // T1: cost
		{17500, 17200}, // dip: stop never moves down
		{19400, 18400}, // T2: stop to T1
		{22700, 20430}, // past last target: 10% below best 227
		{21500, 20430}, // dip above the stop: hold
	}
	for i, st := range steps {
		if sig := s.OnTick(tgTick("45001", st.price, time.Duration(2+i)*time.Minute)); sig != nil {
			t.Fatalf("step %d price %d: unexpected exit %+v", i, st.price, sig)
		}
		if got := s.Position().SL; got != st.stop {
			t.Fatalf("step %d price %d: stop %d, want %d", i, st.price, got, st.stop)
		}
	}
	sig := s.OnTick(tgTick("45001", 20400, 10*time.Minute))
	if sig == nil || sig.Action != ActionExit || !strings.HasPrefix(sig.Reason, "TG RAISED STOP") {
		t.Fatalf("ladder exit: %+v", sig)
	}
}

func TestTGLadderNoTargets(t *testing.T) {
	s := ladderTG(t, nil)
	s.OnTick(tgTick("45001", 18800, 2*time.Minute)) // < +10% (189.2)
	if s.Position().SL != 16600 {
		t.Fatalf("stop moved before +10%%: %d", s.Position().SL)
	}
	s.OnTick(tgTick("45001", 18920, 3*time.Minute)) // +10%: cost (trail 170.28 is lower)
	if s.Position().SL != 17200 {
		t.Fatalf("stop at +10%%: %d, want 17200", s.Position().SL)
	}
	s.OnTick(tgTick("45001", 22000, 4*time.Minute))
	if s.Position().SL != 19800 {
		t.Fatalf("trail: %d, want 19800", s.Position().SL)
	}
}

func TestTGLadderAndFollowUpHigherWins(t *testing.T) {
	s := ladderTG(t, []int64{18400, 19400})
	s.OnTick(tgTick("45001", 18000, 2*time.Minute))
	// "Sl ctc kar lena" before T1: stop to the call's entry.
	if _, _, err := s.FollowUp(tgFollow(9, model.TGMoveSL, 17200)); err != nil {
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 19400, 3*time.Minute))
	if s.Position().SL != 18400 {
		t.Fatalf("ladder after follow-up: %d", s.Position().SL)
	}
	// A later follow-up below the ladder stop is refused.
	if _, _, err := s.FollowUp(tgFollow(9, model.TGMoveSL, 17500)); err == nil {
		t.Fatal("follow-up lowered the ladder stop")
	}
}

func TestTGLadderSurvivesRestore(t *testing.T) {
	s := ladderTG(t, []int64{18400, 19400})
	s.OnTick(tgTick("45001", 19400, 2*time.Minute))
	p := *s.Position()

	r := NewTelegramSignal("", 65, TelegramSignalConfig{LadderTrailPct: 10})
	r.Restore(p)
	r.OnTick(tgTick("45001", 22700, 3*time.Minute))
	if r.Position().SL != 20430 {
		t.Fatalf("restored ladder: %d", r.Position().SL)
	}
}

func TestTGSetLevels(t *testing.T) {
	s := newTG(t)
	var events []string
	s.SetOnEvent(func(_, ev, _ string) { events = append(events, ev) })
	if err := s.SetLevels(SideCall, "45001", LevelEdit{FNOSL: 11000}); err == nil {
		t.Fatal("edit with no position")
	}
	s.OnTick(tgTick("45001", 12000, time.Minute))

	refused := map[string]struct {
		side PositionSide
		tok  string
		e    LevelEdit
	}{
		"index stop":         {SideCall, "45001", LevelEdit{IndexStop: 2400000}},
		"wrong side":         {SidePut, "45001", LevelEdit{FNOSL: 11000}},
		"wrong token":        {SideCall, "45002", LevelEdit{FNOSL: 11000}},
		"stop above LTP":     {SideCall, "45001", LevelEdit{FNOSL: 12000}},
		"target below LTP":   {SideCall, "45001", LevelEdit{FNOTarget: 11900}},
		"stop ok, tgt wrong": {SideCall, "45001", LevelEdit{FNOSL: 11000, FNOTarget: 12000}},
	}
	for name, c := range refused {
		if err := s.SetLevels(c.side, c.tok, c.e); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if p := s.Position(); p.SL != 10000 || p.Target != 16800 || p.ManualSL {
		t.Fatalf("refused edit changed position %+v", p)
	}

	// A hand stop may sit below the call's stop too; the user decides.
	if err := s.SetLevels(SideCall, "NFO:45001", LevelEdit{FNOSL: 9000, FNOTarget: 15000}); err != nil {
		t.Fatal(err)
	}
	if p := s.Position(); p.SL != 9000 || p.Target != 15000 || !p.ManualSL {
		t.Fatalf("after edit %+v", p)
	}
	if err := s.SetLevels(SideCall, "", LevelEdit{FNOTarget: -1}); err != nil {
		t.Fatal(err)
	}
	if p := s.Position(); p.Target != 0 || p.SL != 9000 {
		t.Fatalf("target not removed %+v", p)
	}
	if strings.Join(events, ",") != "FIRST_TICK,ENTERED,LEVELS_SET,LEVELS_SET" {
		t.Fatalf("events %v", events)
	}
	if sig := s.OnTick(tgTick("45001", 9500, 2*time.Minute)); sig != nil {
		t.Fatalf("old stop still active: %+v", sig)
	}
	sig := s.OnTick(tgTick("45001", 9000, 3*time.Minute))
	if sig == nil || sig.Action != ActionExit || !strings.HasPrefix(sig.Reason, "TG MANUAL STOP") {
		t.Fatalf("manual stop exit %+v", sig)
	}
}

// Every way a waiting call leaves without an entry reaches the drop hook.
func TestTGDropHook(t *testing.T) {
	cases := []struct {
		name string
		run  func(s *TelegramSignal)
		want string
	}{
		{"chase miss", func(s *TelegramSignal) { s.OnTick(tgTick("45001", 12700, time.Minute)) }, "missed"},
		{"expired", func(s *TelegramSignal) { s.OnTick(tgTick("45001", 11000, 31*time.Minute)) }, "expired"},
		{"caller cancel", func(s *TelegramSignal) { s.FollowUp(tgFollow(9, model.TGCancel, 0)) }, ""},
		{"EOD", func(s *TelegramSignal) { s.ForceExitAll("EOD") }, "EOD"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newTG(t)
			var got []string
			s.SetOnDrop(func(a TGArm, reason string) {
				if a.IndexToken != "99926000" || a.Call.Strike != 24500 {
					t.Errorf("arm %+v", a)
				}
				got = append(got, reason)
			})
			c.run(s)
			if len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Fatalf("drops %q, want one containing %q", got, c.want)
			}
		})
	}

	s := newTG(t)
	s.SetOnDrop(func(TGArm, string) { t.Fatal("entry reported as drop") })
	if sig := s.OnTick(tgTick("45001", 12100, time.Minute)); sig == nil {
		t.Fatal("no entry")
	}
}

// TRADE WITH VIKASH: a call waits for the caller's "Active" reply, never
// for the price, and buys on it within the chase limit.
func TestTGWaitActive(t *testing.T) {
	newWait := func(t *testing.T) *TelegramSignal {
		s := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true})
		if _, err := s.Arm(tgArm()); err != nil {
			t.Fatal(err)
		}
		return s
	}
	active := tgFollow(9, model.TGActivate, 0)

	// Price through the entry does not buy; Active then buys at once.
	s := newWait(t)
	if sig := s.OnTick(tgTick("45001", 12300, time.Minute)); sig != nil {
		t.Fatalf("bought on price: %+v", sig)
	}
	sig, res, err := s.FollowUp(active)
	if err != nil || res != "ENTERED" || sig == nil || sig.Action != ActionBuy || sig.Price != 12300 || sig.StrategyName != "TG_VIKASH" {
		t.Fatalf("active: %+v %s %v", sig, res, err)
	}

	// Active before any price: buys on the next tick, even below the entry.
	s = newWait(t)
	if sig, res, err := s.FollowUp(active); sig != nil || res != "ACTIVE" || err != nil {
		t.Fatalf("active without price: %+v %s %v", sig, res, err)
	}
	if sig := s.OnTick(tgTick("45001", 11800, time.Minute)); sig == nil || sig.Price != 11800 {
		t.Fatalf("no entry after Active: %+v", sig)
	}

	// Active with the premium past the chase limit: dropped, no trade.
	s = newWait(t)
	s.OnTick(tgTick("45001", 13000, time.Minute))
	if sig, res, _ := s.FollowUp(active); sig != nil || res != "DROPPED" || len(s.Arms()) != 0 {
		t.Fatalf("chased on Active: %+v %s", sig, res)
	}

	// Before Active the stop does not drop the call: it keeps waiting and
	// notes the touch once. Active at the stop refuses it then.
	s = newWait(t)
	var evs []string
	s.SetOnEvent(func(_, ev, d string) { evs = append(evs, ev+" "+d) })
	s.OnTick(tgTick("45001", 11000, time.Minute))
	s.OnTick(tgTick("45001", 9900, 2*time.Minute))
	s.OnTick(tgTick("45001", 9800, 3*time.Minute))
	if len(s.Arms()) != 1 {
		t.Fatal("waiting call dropped on its stop before Active")
	}
	if strings.Join(evs, "|") != "FIRST_TICK premium=11000|AT_STOP_WAITING premium 9900 at stop 10000, still waiting for Active" {
		t.Fatalf("events %q", evs)
	}
	if sig, res, _ := s.FollowUp(active); sig != nil || res != "DROPPED" || len(s.Arms()) != 0 {
		t.Fatalf("Active at the stop: %+v %s", sig, res)
	}
	if !strings.HasPrefix(evs[len(evs)-1], "DROPPED premium 9800 at stop 10000 when Active") {
		t.Fatalf("drop reason %q", evs[len(evs)-1])
	}

	// Price back above the stop, then Active: buys.
	s = newWait(t)
	s.OnTick(tgTick("45001", 11000, time.Minute))
	s.OnTick(tgTick("45001", 9900, 2*time.Minute))
	s.OnTick(tgTick("45001", 11500, 3*time.Minute))
	if sig, res, _ := s.FollowUp(active); sig == nil || res != "ENTERED" || sig.Price != 11500 {
		t.Fatalf("Active after recovery: %+v %s", sig, res)
	}

	// No Active within the window: dropped, saying the caller did not confirm.
	s = newWait(t)
	evs = nil
	s.SetOnEvent(func(_, ev, d string) { evs = append(evs, ev+" "+d) })
	s.OnTick(tgTick("45001", 11000, 16*time.Minute))
	if len(s.Arms()) != 0 || len(evs) == 0 || evs[0] != "DROPPED expired: no Active from the caller within 15m0s (entry 12000)" {
		t.Fatalf("expire %q", evs)
	}

	// A strategy that buys on price ignores Active, and Active never exits a held trade.
	s = newTG(t)
	if _, _, err := s.FollowUp(active); err == nil {
		t.Fatal("price strategy acted on Active")
	}
	s.OnTick(tgTick("45001", 12100, time.Minute))
	if sig, _, err := s.FollowUp(active); sig != nil || err == nil || s.Position() == nil {
		t.Fatalf("Active on a held trade: %+v %v", sig, err)
	}
}

// A premium that starts below the call's stop is a breakout call: it
// waits for the entry instead of being dropped. Indian Operator #1850 on
// 27 Oct: "CE 22700 above 130, SL 122" with the premium at 99.60; the
// caller then posted 132…150 and "First target done".
func TestTGBreakoutFromBelowStop(t *testing.T) {
	s := NewTelegramSignal("", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, LadderTrailPct: 10, ArmFor: 15 * time.Minute})
	a := tgArm()
	a.Call.TriggerPaise, a.Call.SLPaise, a.Call.Targets = 13000, 12200, []int64{14200, 15400}
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	if sig := s.OnTick(tgTick("45001", 9960, time.Minute)); sig != nil || len(s.Arms()) != 1 {
		t.Fatalf("breakout call dropped or entered below its stop: %+v", sig)
	}
	s.OnTick(tgTick("45001", 12500, 4*time.Minute)) // between stop and entry
	sig := s.OnTick(tgTick("45001", 13200, 5*time.Minute))
	if sig == nil || sig.Action != ActionBuy || sig.Price != 13200 {
		t.Fatalf("no entry at 132: %+v", sig)
	}
	s.OnTick(tgTick("45001", 14400, 8*time.Minute)) // T1: stop to cost
	if p := s.Position(); p == nil || p.SL != 13200 {
		t.Fatalf("ladder after T1: %+v", p)
	}

	// Once above the stop, a fall back to it keeps the call waiting.
	s = NewTelegramSignal("", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 15 * time.Minute})
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 9960, time.Minute))
	s.OnTick(tgTick("45001", 12500, 2*time.Minute))
	s.OnTick(tgTick("45001", 12100, 3*time.Minute))
	if len(s.Arms()) != 1 {
		t.Fatal("call dropped after falling back to its stop")
	}
}

// WaitActive with the premium below the stop: Active waits, buys once
// the premium is above the stop.
func TestTGWaitActiveBelowStop(t *testing.T) {
	s := NewTelegramSignal("TG_VIKASH", 65, TelegramSignalConfig{MaxChasePct: 5, MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true})
	if _, err := s.Arm(tgArm()); err != nil { // trigger 120, SL 100
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 9000, time.Minute))
	if sig, res, err := s.FollowUp(tgFollow(9, model.TGActivate, 0)); sig != nil || res != "ACTIVE" || err != nil || len(s.Arms()) != 1 {
		t.Fatalf("active below stop: %+v %s %v", sig, res, err)
	}
	if sig := s.OnTick(tgTick("45001", 9500, 2*time.Minute)); sig != nil {
		t.Fatalf("bought below stop: %+v", sig)
	}
	if sig := s.OnTick(tgTick("45001", 11000, 3*time.Minute)); sig == nil || sig.Price != 11000 {
		t.Fatalf("no entry above stop: %+v", sig)
	}
}

// Entering one call ends the channel's other waiting calls as DROPPED
// (drop callback fired), so their contexts close and contracts release.
func TestTGEntryDropsOtherWaitingCalls(t *testing.T) {
	s := newTG(t)
	other := tgArm()
	other.Call.MsgID, other.Call.Strike, other.FNOToken = 10, 24600, "45002"
	if _, err := s.Arm(other); err != nil {
		t.Fatal(err)
	}
	var dropped []string
	s.SetOnDrop(func(a TGArm, reason string) { dropped = append(dropped, a.Call.Key()) })
	if sig := s.OnTick(tgTick("45001", 12100, time.Minute)); sig == nil || sig.Action != ActionBuy {
		t.Fatalf("entry %+v", sig)
	}
	if len(dropped) != 1 || dropped[0] != other.Call.Key() {
		t.Fatalf("dropped %v, want %s", dropped, other.Call.Key())
	}
	if len(s.Arms()) != 0 {
		t.Fatalf("arms left %+v", s.Arms())
	}
}
