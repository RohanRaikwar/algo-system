package tgsignal

import (
	"context"
	"testing"

	"trading-systemv1/internal/model"
)

// LIVELONG HARI, Dec 8 (#192855): the caller posts the call, then price
// posts and the exit without replying to it. Each one belongs to the
// chat's latest open call.
const livelongCall = "0 to HERO\n\nNIFTY 25950 CE 📊\n\nBUY. Range 30-32\n\nSL. 15\n\nTARGET 45+🎯"

func TestUnrepliedPricePostActivates(t *testing.T) {
	h, s, _ := newTestHandler(t, nil)
	h.onMessage(context.Background(), msg(1, livelongCall), tNow)
	h.onMessage(context.Background(), msg(2, "29😍😍"), tNow) // below entry: context
	if len(s.follows) != 0 {
		t.Fatalf("below entry confirmed: %+v", s.follows)
	}
	h.onMessage(context.Background(), msg(3, "25950"), tNow) // a strike, not a premium
	if len(s.follows) != 0 {
		t.Fatalf("strike read as a price: %+v", s.follows)
	}
	h.onMessage(context.Background(), msg(4, "31😍😍"), tNow)
	if got := activates(s); len(got) != 1 || got[0] != "42:4→42:1" {
		t.Fatalf("activates %v", got)
	}
	h.onMessage(context.Background(), msg(5, "32😍😍"), tNow)
	if len(activates(s)) != 1 {
		t.Fatalf("confirmed twice: %v", activates(s))
	}
}

func TestUnrepliedExitWithPrice(t *testing.T) {
	for _, text := range []string{"Exit 28-29", "Exit at 28-29", "EXIT @ 29", "exit 28.5", "Exit 28 to 29"} {
		if !saysExit(text) {
			t.Errorf("%q not an exit", text)
		}
	}
	for _, text := range []string{"Exit 28-29 and buy 26000 PE", "exit kar do sab gold se", "Exited at 45 target done"} {
		if saysExit(text) {
			t.Errorf("%q read as a bare exit", text)
		}
	}

	// Waiting call: the exit cancels it.
	h, s, _ := newTestHandler(t, nil)
	h.onMessage(context.Background(), msg(1, livelongCall), tNow)
	h.onMessage(context.Background(), msg(2, "Exit 28-29"), tNow)
	if len(s.follows) != 1 || s.follows[0].Action != model.TGCancel || s.follows[0].CallKey() != "42:1" {
		t.Fatalf("waiting call: %+v", s.follows)
	}

	// Bought: the exit sells at once.
	h, s, _ = newTestHandler(t, nil)
	h.onMessage(context.Background(), msg(1, livelongCall), tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.onMessage(context.Background(), msg(2, "Exit 28-29"), tNow)
	if len(s.follows) != 1 || s.follows[0].Action != model.TGExit || s.follows[0].CallKey() != "42:1" {
		t.Fatalf("held call: %+v", s.follows)
	}
}

// A reaction on a channel post arrives as an edit with the same text: it
// is the post seen again, not a second exit. A changed text is new.
func TestSameTextEditIsNotNew(t *testing.T) {
	h, s, _ := newTestHandler(t, nil)
	h.onMessage(context.Background(), msg(1, livelongCall), tNow)
	h.ctxs.outcome("42:1", TGEventEntered, tNow)
	h.onMessage(context.Background(), msg(2, "Exit 28-29"), tNow)
	again := msg(2, "Exit 28-29")
	again.Edited, again.Posted = true, tNow
	h.onMessage(context.Background(), again, tNow)
	if len(s.follows) != 1 {
		t.Fatalf("exit sent %d times: %+v", len(s.follows), s.follows)
	}
	if seenKey(msg(2, "Exit 28-29")) == seenKey(msg(2, "Exit 30")) {
		t.Fatal("changed text has the same key")
	}
}
