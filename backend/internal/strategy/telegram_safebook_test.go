package strategy

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Dec 31 TRADEVIX: "Safe trade book small profit, and safe day" while
// SENSEX 81800 PE was held; ignored, then stopped out. The caller's advice
// sells a trade in profit and leaves any other one alone.

const tgSafeBook = model.TGFollowUpAction("safe_book")

func safeBookTG(t *testing.T) (*TelegramSignal, *[]string) {
	t.Helper()
	s := newTG(t)
	var ev []string
	s.SetOnEvent(func(_, e, d string) { ev = append(ev, e+" "+d) })
	return s, &ev
}

func TestTGSafeBookInProfitSells(t *testing.T) {
	s, ev := safeBookTG(t)
	s.OnTick(tgTick("45001", 12100, time.Minute))
	s.OnTick(tgTick("45001", 12200, 2*time.Minute))
	sig, res, err := s.FollowUp(tgWaitFollow(10, tgSafeBook, 3*time.Minute))
	if err != nil || res != "EXIT" || sig == nil || sig.Action != ActionExit || sig.ExitLots != 0 {
		t.Fatalf("safe book in profit: %s %v %+v", res, err, sig)
	}
	if s.Position() != nil || len(s.Arms()) != 0 {
		t.Fatalf("not finished: pos %+v arms %+v", s.Position(), s.Arms())
	}
	last := (*ev)[len(*ev)-1]
	if !strings.HasPrefix(last, "EXIT ") || !strings.Contains(last, "book small profit") {
		t.Fatalf("event %q", last)
	}
	if sig, _, err := s.FollowUp(tgWaitFollow(11, tgSafeBook, 4*time.Minute)); err == nil || sig != nil {
		t.Fatalf("sold twice: %+v %v", sig, err)
	}
}

func TestTGSafeBookNotInProfitKeeps(t *testing.T) {
	for name, last := range map[string]int64{"loss": 11000, "at the buy price": 12100} {
		t.Run(name, func(t *testing.T) {
			s, ev := safeBookTG(t)
			s.OnTick(tgTick("45001", 12100, time.Minute))
			s.OnTick(tgTick("45001", last, 2*time.Minute))
			before := *s.Position()
			sig, res, err := s.FollowUp(tgWaitFollow(10, tgSafeBook, 3*time.Minute))
			if err != nil || sig != nil || res != "BOOK_SKIPPED" {
				t.Fatalf("%s %v %+v", res, err, sig)
			}
			p := s.Position()
			if p == nil || p.SL != before.SL || p.Target != before.Target {
				t.Fatalf("trade changed: %+v", p)
			}
			if l := (*ev)[len(*ev)-1]; !strings.HasPrefix(l, "BOOK_SKIPPED premium ") {
				t.Fatalf("event %q", l)
			}
			// The stop still works.
			if sig := s.OnTick(tgTick("45001", 9900, 4*time.Minute)); sig == nil || sig.Action != ActionExit {
				t.Fatalf("no stop exit: %+v", sig)
			}
		})
	}
}

func TestTGSafeBookBeforeEntryKeepsWaiting(t *testing.T) {
	s, _ := safeBookTG(t)
	sig, res, err := s.FollowUp(tgWaitFollow(10, tgSafeBook, 30*time.Second))
	if err != nil || sig != nil || res != "BOOK_SKIPPED" || len(s.Arms()) != 1 {
		t.Fatalf("%s %v %+v arms %d", res, err, sig, len(s.Arms()))
	}
	if sig := s.OnTick(tgTick("45001", 12100, time.Minute)); sig == nil || sig.Action != ActionBuy {
		t.Fatalf("waiting call no longer buys: %+v", sig)
	}
}

func TestTGSafeBookUnfilledEntryKept(t *testing.T) {
	s := NewTelegramSignal("", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, EntryCapPaise: 100})
	if _, err := s.Arm(tgArm()); err != nil {
		t.Fatal(err)
	}
	s.OnTick(tgTick("45001", 11900, time.Minute))
	s.OnTick(tgTick("45001", 12100, time.Minute))
	if p := s.Position(); p == nil || !p.Resting {
		t.Fatalf("no resting entry: %+v", p)
	}
	s.OnTick(tgTick("45001", 12500, 2*time.Minute))
	sig, res, err := s.FollowUp(tgWaitFollow(10, tgSafeBook, 3*time.Minute))
	if err != nil || sig != nil || res != "BOOK_SKIPPED" || s.Position() == nil {
		t.Fatalf("%s %v %+v", res, err, sig)
	}
}
