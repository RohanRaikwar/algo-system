package tgsignal

import (
	"context"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// openCall opens a context for a NIFTY call in chat 42.
func openCall(cs *contexts, id int, strike int64, opt string, entry, sl int64) *tradeCtx {
	tc, _ := cs.open(model.TGSignal{ChatID: 42, MsgID: id, Underlying: "NIFTY", Strike: strike, OptionType: opt,
		TriggerPaise: entry, SLPaise: sl}, true, tNow)
	return tc
}

// "Active" with two open calls belongs to the one still waiting for it,
// not to the latest call when that one is already bought.
func TestLinkActiveGoesToWaitingCall(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 10000, 8000)
	openCall(cs, 2, 26000, "PE", 10000, 8000)
	cs.outcome("42:2", TGEventEntered, tNow)
	tc, l := cs.link(msg(3, "Active"), tNow)
	if tc == nil || tc.call.MsgID != 1 || l != linkScored {
		t.Fatalf("Active linked to %v (%v), want call 1 scored", tc, l)
	}
}

// A bare price post goes to the only open call whose premiums it fits.
func TestLinkPriceFitsOneCall(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 10000, 8000)  // 80 … 200
	openCall(cs, 2, 26000, "PE", 30000, 25000) // 250 … 600
	if tc, l := cs.link(msg(3, "95🔥🔥"), tNow); tc == nil || tc.call.MsgID != 1 || l != linkScored {
		t.Fatalf("95 linked to %v (%v), want call 1", tc, l)
	}
	if tc, l := cs.link(msg(4, "➡️310🔥"), tNow); tc == nil || tc.call.MsgID != 2 || l != linkScored {
		t.Fatalf("310 linked to %v (%v), want call 2", tc, l)
	}
}

// When the latest call fits the price, it wins even when an older call's
// entry is nearer: callers post a running price tape for the call they
// just posted (Dec 8 #247950 "Buy above 160", then "161" … "168"; the
// older #247867 "Buy above 165" was still open).
func TestLinkPriceLatestFits(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 26050, "PE", 16500, 8250) // 82.5 … 330, entry 165
	openCall(cs, 2, 26000, "CE", 16000, 8000) // 80 … 320, entry 160, latest
	if tc, l, why := cs.linkWhy(msg(3, "165"), tNow); tc == nil || tc.call.MsgID != 2 || l != linkScored || why != "price fits the latest call" {
		t.Fatalf("165 linked to %v (%v, %q), want call 2", tc, l, why)
	}
}

// When the latest call does not fit and two older calls do, nothing
// picks one.
func TestLinkPriceTwoOlderFitIsGuess(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 10000, 6000)  // 60 … 200
	openCall(cs, 2, 26000, "PE", 12000, 9000)  // 90 … 240
	openCall(cs, 3, 26100, "PE", 40000, 35000) // 350 … 800, latest
	if tc, l := cs.link(msg(4, "105"), tNow); tc == nil || tc.call.MsgID != 3 || l != linkGuess {
		t.Fatalf("105 linked to %v (%v), want a guess", tc, l)
	}
}

// A post naming a contract goes to the call on that contract.
func TestLinkContractNamed(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 10000, 8000)
	openCall(cs, 2, 26000, "PE", 10000, 8000)
	if tc, l := cs.link(msg(3, "25950 CE exit now"), tNow); tc == nil || tc.call.MsgID != 1 || l != linkScored {
		t.Fatalf("named contract linked to %v (%v), want call 1", tc, l)
	}
	if tc, l := cs.link(msg(4, "26000 put book karo"), tNow); tc == nil || tc.call.MsgID != 2 || l != linkScored {
		t.Fatalf("named contract linked to %v (%v), want call 2", tc, l)
	}
}

// Nothing tells two open calls apart: the latest is only a guess.
func TestLinkTieIsGuess(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 10000, 8000)
	openCall(cs, 2, 26000, "PE", 10000, 8000)
	if tc, l := cs.link(msg(3, "Exit"), tNow); tc == nil || tc.call.MsgID != 2 || l != linkGuess {
		t.Fatalf("Exit linked to %v (%v), want call 2 as a guess", tc, l)
	}
}

// One open call: unchanged, the latest open call.
func TestLinkSingleOpenCall(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 10000, 8000)
	if tc, l := cs.link(msg(3, "Exit"), tNow); tc == nil || tc.call.MsgID != 1 || l != linkLatest {
		t.Fatalf("Exit linked to %v (%v), want call 1 latest", tc, l)
	}
}

// A guessed exit is never sold on the regex: the LLM, told about the
// other open calls, must say it is about this call.
func TestGuessedExitNeedsLLM(t *testing.T) {
	r := &fakeReader{res: llmCall(22750, "PE", "191", "182")}
	h, s, _ := newTestHandler(t, r)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	r.res = llmCall(22800, "PE", "191", "182")
	h.onMessage(context.Background(), msg(2, "🟢 BUY NIFTY PE 22800\n\n💰 Entry: Near Above 191.00\n🎯 Target:1st: ₹202.00 , 2ND:221 \n🛑 Stop Loss: ₹182.00"), tNow)
	h.ctxs.outcome("42:2", TGEventEntered, tNow)

	r.res = LLMResult{Kind: "follow_up", Action: "exit", Confidence: "high", AboutCall: false, Reason: "unclear which call"}
	h.onMessage(context.Background(), msg(3, "Exit"), tNow)
	if len(s.follows) != 0 {
		t.Fatalf("guessed exit acted: %+v", s.follows)
	}

	r.res = LLMResult{Kind: "follow_up", Action: "exit", Confidence: "high", AboutCall: true, Reason: "exit the open trade"}
	h.onMessage(context.Background(), msg(4, "Exit"), tNow.Add(time.Second))
	if len(s.follows) != 1 || s.follows[0].Action != model.TGExit || s.follows[0].CallKey() != "42:2" {
		t.Fatalf("LLM-confirmed exit %+v", s.follows)
	}
}

// Without an LLM a guessed post is never acted on.
func TestGuessedExitNoLLM(t *testing.T) {
	h, s, _ := newTestHandler(t, nil)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.onMessage(context.Background(), msg(2, "🟢 BUY NIFTY PE 22800\n\n💰 Entry: Near Above 191.00\n🎯 Target:1st: ₹202.00 , 2ND:221 \n🛑 Stop Loss: ₹182.00"), tNow)
	h.ctxs.outcome("42:2", TGEventEntered, tNow)
	h.onMessage(context.Background(), msg(3, "Exit"), tNow)
	if len(s.follows) != 0 {
		t.Fatalf("guessed exit acted without LLM: %+v", s.follows)
	}
}

// A guess shows the LLM the other open calls.
func TestGuessPromptListsOtherCalls(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 10000, 8000)
	tc := openCall(cs, 2, 26000, "PE", 10000, 8000)
	p := cs.prompt(tc, linkGuess)
	if !strings.Contains(p, "msg 1: BUY NIFTY 25950 CE") || !strings.Contains(p, "about_call true only if") {
		t.Fatalf("guess prompt:\n%s", p)
	}
}

// linkOf is the journal's link column of message id in chat 42.
func linkOf(t *testing.T, j *Journal, id int) string {
	t.Helper()
	rows, err := j.LexRows(time.Time{}, 42)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, r := range rows {
		if r.MsgID == id {
			got = r.Link
		}
	}
	return got
}

// The journal keeps how each post was linked and why.
func TestJournalLink(t *testing.T) {
	h, _, j := newTestHandler(t, nil)
	h.onMessage(context.Background(), msg(1, realCall), tNow)
	h.onMessage(context.Background(), reply(2, 1, "190🔥"), tNow)
	h.onMessage(context.Background(), msg(3, "Exit"), tNow)
	h.onMessage(context.Background(), msg(4, "🟢 BUY NIFTY PE 22800\n\n💰 Entry: Near Above 191.00\n🎯 Target:1st: ₹202.00 , 2ND:221 \n🛑 Stop Loss: ₹182.00"), tNow)
	h.ctxs.outcome("42:4", TGEventEntered, tNow)
	h.onMessage(context.Background(), msg(5, "Active"), tNow)
	h.onMessage(context.Background(), msg(6, "Exit"), tNow)
	for id, want := range map[int]string{
		1: "",
		2: "reply",
		3: "latest",
		5: "scored: only call waiting for Active (of 2 open: 1, 4)",
		6: "guess: posted last (of 2 open: 1, 4)",
	} {
		if got := linkOf(t, j, id); got != want {
			t.Errorf("msg %d link %q, want %q", id, got, want)
		}
	}
}

func TestLinkWhy(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 10000, 8000)
	openCall(cs, 2, 26000, "PE", 30000, 25000)
	for text, want := range map[string]string{
		"25950 CE exit now": "names its contract",
		"95🔥":               "price fits only its premiums",
	} {
		if _, _, why := cs.linkWhy(msg(3, text), tNow); why != want {
			t.Errorf("%q why %q, want %q", text, why, want)
		}
	}
	openCall(cs, 3, 26100, "PE", 18000, 9000) // 90 … 360, latest
	if _, _, why := cs.linkWhy(msg(4, "175"), tNow); why != "price fits the latest call" {
		t.Errorf("why %q", why)
	}
}

// "Active 175" with the latest call already bought: the price rule
// picks among the calls still waiting, not the bought latest.
func TestLinkActivePriceSkipsHeldLatest(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 17000, 9000)
	openCall(cs, 2, 26000, "PE", 17500, 9000)
	openCall(cs, 3, 26100, "PE", 17000, 9000)
	cs.outcome("42:3", TGEventEntered, tNow)
	if tc, l, why := cs.linkWhy(msg(4, "Active 175"), tNow); tc == nil || tc.call.MsgID != 2 || l != linkScored || why != "price fits the latest call" {
		t.Fatalf("linked to %v (%v, %q), want call 2", tc, l, why)
	}
}

// A call not bought within its arm window (ARMED "waits 90m") no longer
// counts as open for attribution, even when its DROPPED never came
// (Dec 7: #192632 armed 09:26 was still "open" at 14:51).
func TestLinkSkipsExpiredArm(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25950, "CE", 10000, 8000)
	cs.outcomeDetail("42:1", TGEventArmed, "NIFTY… above 10000 SL 8000 (AGREE), waits 90m", tNow)
	later := tNow.Add(100 * time.Minute)
	tc, _ := cs.open(model.TGSignal{ChatID: 42, MsgID: 2, Underlying: "NIFTY", Strike: 26000, OptionType: "PE", TriggerPaise: 10000, SLPaise: 8000}, true, later)
	cs.outcomeDetail("42:2", TGEventArmed, "waits 90m", later)
	if got, l := cs.link(msg(3, "Exit"), later.Add(time.Minute)); got != tc || l != linkLatest {
		t.Fatalf("linked to %v (%v), want call 2 as the only open call", got, l)
	}
	// A bought call stays open past the window.
	cs.outcome("42:1", TGEventEntered, tNow.Add(time.Minute))
	if _, l := cs.link(msg(4, "Exit"), later.Add(time.Minute)); l != linkGuess {
		t.Fatalf("held call dropped from attribution: %v", l)
	}
}

// An exit with the caller's price picks the call that price fits (Dec 8
// #192863 "Exit 28-29": #192855 entry 30 SL 15, not #192753 entry 165).
func TestLinkExitPriceFits(t *testing.T) {
	cs := newContexts()
	openCall(cs, 1, 25800, "CE", 16500, 15000)
	openCall(cs, 2, 25950, "CE", 3000, 1500)
	if tc, l, why := cs.linkWhy(msg(3, "Exit 28-29"), tNow); tc == nil || tc.call.MsgID != 2 || l != linkScored || why != "price fits the latest call" {
		t.Fatalf("linked to %v (%v, %q)", tc, l, why)
	}
	openCall(cs, 4, 26000, "PE", 3000, 1500) // two calls now fit 28
	if _, l := cs.link(msg(5, "Exit 160"), tNow); l != linkScored {
		t.Fatalf("Exit 160: %v, want scored onto call 1", l)
	}
}
