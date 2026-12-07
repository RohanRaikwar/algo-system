package strategy

import (
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// A range call ("BUY. Range 120-23", EntryHighPaise 12300) caps the entry
// LIMIT at the range top, even when the per-index cap would allow more or
// less: the caller's range is the limit.
func TestTGRangeTopIsCap(t *testing.T) {
	for _, tc := range []struct {
		name    string
		high    int64
		premium int64
		want    string
		limit   int64
	}{
		{"inside range", 12300, 12250, "ENTERED", 12300},
		{"at range top", 12300, 12300, "ENTERED", 12300},
		{"above narrow range, under default cap", 12300, 12350, "DROPPED", 0},
		{"wide range above default cap", 12800, 12700, "ENTERED", 12800},
		{"no range: default cap", 0, 12450, "ENTERED", 12500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewTelegramSignal("TG_X", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute,
				WaitActive: true, EntryCapPaise: 500})
			a := tgArm() // entry 120, SL 100
			a.Call.EntryHighPaise = tc.high
			if _, err := s.Arm(a); err != nil {
				t.Fatal(err)
			}
			var dropped string
			s.SetOnEvent(func(_, ev, d string) {
				if ev == "DROPPED" {
					dropped = d
				}
			})
			s.OnTick(tgTick("45001", tc.premium, time.Minute))
			sig, res, err := s.FollowUp(tgFollow(9, model.TGActivate, 0))
			if err != nil || res != tc.want {
				t.Fatalf("%s %v", res, err)
			}
			if tc.want == "DROPPED" {
				if sig != nil || !strings.Contains(dropped, "above cap") {
					t.Fatalf("traded above the range: %+v %q", sig, dropped)
				}
				return
			}
			if sig == nil || sig.EntryLimitPaise != tc.limit {
				t.Fatalf("sig %+v", sig)
			}
		})
	}
}

// A range call with the cap turned off (no-cap mode) stays in that mode.
func TestTGRangeNoCapMode(t *testing.T) {
	s := NewTelegramSignal("TG_X", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true})
	c := tgArm().Call
	c.EntryHighPaise = 12300
	if got := s.capFor(c); got != 0 {
		t.Fatalf("capFor = %d, want 0", got)
	}
}

// modify_entry moves the range with the entry, same width.
func TestTGEntryModifyMovesRange(t *testing.T) {
	s := NewTelegramSignal("TG_X", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 15 * time.Minute, WaitActive: true, EntryCapPaise: 500})
	a := tgArm()
	a.Call.EntryHighPaise = 12300
	if _, err := s.Arm(a); err != nil {
		t.Fatal(err)
	}
	f := tgFollow(9, model.TGModifyEntry, 0)
	f.NewEntryPaise = 11000
	if _, res, err := s.FollowUp(f); err != nil || res != TGEntryModified {
		t.Fatalf("%s %v", res, err)
	}
	if c := s.Arms()[0].Call; c.TriggerPaise != 11000 || c.EntryHighPaise != 11300 {
		t.Fatalf("call %+v", c)
	}
}

// A buy-on-price channel with its own cap (₹10): call #247749, entry 171,
// premium already 179.55 at the call. It buys at once with a LIMIT at 181
// (and the exchange trigger at the entry); a premium above 181 rests the
// LIMIT, never chased.
func TestTGChannelCapPriceMode(t *testing.T) {
	newS := func() *TelegramSignal {
		s := NewTelegramSignal("TG_NIFTY_CALL", 65, TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 90 * time.Minute, EntryCapPaise: 500,
			EntryCapByIndex: map[string]int64{"NIFTY": 500}})
		s.SetEntryCap(1000)
		a := tgArm()
		a.Call.TriggerPaise, a.Call.SLPaise, a.Call.Targets = 17100, 16100, nil
		if _, err := s.Arm(a); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := newS()
	sig := s.OnTick(tgTick("45001", 17955, time.Second))
	if sig == nil || sig.EntryLimitPaise != 18100 || sig.EntryTriggerPaise != 17100 {
		t.Fatalf("sig %+v", sig)
	}
	s = newS()
	if sig := s.OnTick(tgTick("45001", 18300, time.Second)); sig == nil || sig.EntryLimitPaise != 18100 {
		t.Fatalf("above the cap: %+v", sig)
	}
	// The range top still wins over the channel cap.
	s = NewTelegramSignal("TG_X", 65, TelegramSignalConfig{EntryCapPaise: 500})
	s.SetEntryCap(1000)
	c := tgArm().Call
	c.EntryHighPaise = c.TriggerPaise + 300
	if got := s.capFor(c); got != 300 {
		t.Fatalf("capFor with range = %d", got)
	}
	c.EntryHighPaise = 0
	if got := s.capFor(c); got != 1000 {
		t.Fatalf("capFor channel = %d", got)
	}
}
