package tgsignal

import (
	"fmt"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"trading-systemv1/internal/model"
)

// joinReader agrees with any call it can parse and calls the rest noise.
func joinReader(text, _ string) (LLMResult, error) {
	if sig, err := Parse(text); err == nil || err == ErrNoSL {
		return LLMResult{Kind: "new_call", Underlying: sig.Underlying, Strike: sig.Strike, OptionType: sig.OptionType,
			Trigger: paiseStr(sig.TriggerPaise), SL: paiseStr(sig.SLPaise), Confidence: "high"}, nil
	}
	return LLMResult{Kind: "noise", Action: "none", Confidence: "high"}, nil
}

func paiseStr(p int64) string {
	if p == 0 {
		return ""
	}
	if p%100 == 0 {
		return fmt.Sprint(p / 100)
	}
	return fmt.Sprintf("%d.%02d", p/100, p%100)
}

// at is msg sent at t.
func at(id int, text string, t time.Time) inMsg {
	m := msg(id, text)
	m.Sent = t
	return m
}

func newFragPipeline(t *testing.T) (*handler, *safeSink, *Journal) {
	h, s, j := newPipeline(t, &scriptReader{res: joinReader}, true)
	h.frags = newFragments(2 * time.Minute)
	h.defs = prodDefaults
	return h, s, j
}

// Dec 7 shape: contract first, "Buy Above ₹200++" next, the levels as a
// reply. The BUY post becomes the call, with the reply's stop.
func TestFragmentsJoinSplitCall(t *testing.T) {
	h, s, _ := newFragPipeline(t)
	h.r.dispatch(msg(1, "NIFTY 26000 CE"), tNow)
	h.r.dispatch(at(2, "Buy Above ₹200++", tNow.Add(2*time.Second)), tNow.Add(2*time.Second))
	h.r.waitIdle()
	c, _ := s.counts()
	if c != 1 {
		t.Fatalf("calls %d, want 1 (contract + BUY)", c)
	}
	got := s.calls[0]
	if got.MsgID != 2 || got.Underlying != "NIFTY" || got.Strike != 26000 || got.OptionType != "CE" || got.TriggerPaise != 20000 {
		t.Fatalf("call %+v", got)
	}
	// "Active" replying to the contract post links to the call.
	h.r.dispatch(func() inMsg { m := reply(3, 1, "Active"); m.Sent = tNow.Add(5 * time.Second); return m }(), tNow.Add(5*time.Second))
	h.r.waitIdle()
	if a := s.actions(); len(a) != 1 || a[0] != string(model.TGActivate) {
		t.Fatalf("follow-ups %v", a)
	}
}

// BUY first, contract after, levels in the same burst: one call, the
// stop read from the levels post.
func TestFragmentsJoinBuyBeforeContract(t *testing.T) {
	h, s, _ := newFragPipeline(t)
	h.r.dispatch(msg(1, "Buy Above ₹200++"), tNow)
	h.r.dispatch(at(2, "SL - 188\n\nTGT - 211-220++", tNow.Add(time.Second)), tNow.Add(time.Second))
	h.r.dispatch(at(3, "NIFTY 26000 CE", tNow.Add(2*time.Second)), tNow.Add(2*time.Second))
	h.r.waitIdle()
	c, _ := s.counts()
	if c != 1 {
		t.Fatalf("calls %d, want 1", c)
	}
	if got := s.calls[0]; got.MsgID != 1 || got.SLPaise != 18800 || got.TriggerPaise != 20000 {
		t.Fatalf("call %+v", got)
	}
}

// Two contracts in the window: ambiguous, never joined.
func TestFragmentsTwoContractsNotJoined(t *testing.T) {
	h, s, _ := newFragPipeline(t)
	h.r.dispatch(msg(1, "NIFTY 26000 CE"), tNow)
	h.r.dispatch(msg(2, "NIFTY 25900 PE"), tNow)
	h.r.dispatch(msg(3, "Buy Above ₹200++"), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 {
		t.Fatalf("calls %d, want 0", c)
	}
}

// Parts older than the window are not joined; a past-trade line is no
// contract part.
func TestFragmentsWindowAndDoneLines(t *testing.T) {
	h, s, _ := newFragPipeline(t)
	h.r.dispatch(msg(1, "NIFTY 26000 CE"), tNow)
	h.r.dispatch(at(2, "Buy Above ₹200++", tNow.Add(3*time.Minute)), tNow.Add(3*time.Minute))
	h.r.dispatch(at(3, "NIFTY 25000 CE target done 240", tNow.Add(3*time.Minute)), tNow.Add(3*time.Minute))
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 {
		t.Fatalf("calls %d, want 0", c)
	}
}

func TestVisionReadText(t *testing.T) {
	cases := []struct {
		in   visionRead
		want string
	}{
		{visionRead{IsCall: true, Underlying: "bank nifty", Strike: 52000, OptionType: "PE", Entry: "₹310", SL: "290", Targets: []string{"330", "x", "350"}},
			"BANKNIFTY 52000 PE\nBUY ABOVE 310\nSL 290\nTARGET 330/350"},
		{visionRead{IsCall: true, Underlying: "LTM", Strike: 4500, OptionType: "CE"}, ""},
		{visionRead{IsCall: false, Underlying: "NIFTY", Strike: 26000, OptionType: "CE"}, ""},
		{visionRead{IsCall: true, Underlying: "NIFTY", Strike: 0, OptionType: "CE"}, ""},
	}
	for i, c := range cases {
		if got := c.in.text(); got != c.want {
			t.Errorf("%d: %q, want %q", i, got, c.want)
		}
	}
}

func TestPhotoOfPicksReadableSize(t *testing.T) {
	media := &tg.MessageMediaPhoto{Photo: &tg.Photo{ID: 7, Sizes: []tg.PhotoSizeClass{
		&tg.PhotoStrippedSize{Type: "i"},
		&tg.PhotoSize{Type: "m", W: 320},
		&tg.PhotoSize{Type: "x", W: 800},
		&tg.PhotoSizeProgressive{Type: "y", W: 1280},
	}}}
	if p := photoOf(media); p == nil || p.Thumb != "y" || p.ID != 7 {
		t.Fatalf("got %+v, want size y (largest up to 1600)", p)
	}
	big := &tg.MessageMediaPhoto{Photo: &tg.Photo{Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "y", W: 1280}, &tg.PhotoSize{Type: "w", W: 2560}}}}
	if p := photoOf(big); p == nil || p.Thumb != "y" {
		t.Fatalf("got %+v, want y over w", p)
	}
	small := &tg.MessageMediaPhoto{Photo: &tg.Photo{Sizes: []tg.PhotoSizeClass{&tg.PhotoSize{Type: "s", W: 90}, &tg.PhotoSize{Type: "m", W: 320}}}}
	if p := photoOf(small); p == nil || p.Thumb != "m" {
		t.Fatalf("got %+v, want the largest", p)
	}
}
