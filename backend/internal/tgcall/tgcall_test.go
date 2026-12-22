package tgcall

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

// run applies names one second apart; "EVENT@-n" is dated n seconds before
// its turn (published late).
func run(events ...Event) (State, []Move) {
	var s State
	var mv []Move
	for i, e := range events {
		if e.At.IsZero() {
			e.At = t0.Add(time.Duration(i) * time.Second)
		}
		mv = append(mv, s.Apply(e))
	}
	return s, mv
}

func ev(names ...string) []Event {
	out := make([]Event, len(names))
	for i, n := range names {
		out[i] = Event{Name: n}
	}
	return out
}

func TestMoves(t *testing.T) {
	for _, c := range []struct {
		name             string
		events           []Event
		phase            Phase
		confirmed, rebuy bool
		last             Move
	}{
		{"no event", nil, None, false, false, Applied},
		{"armed", ev(Armed), Waiting, false, false, Applied},
		{"active", ev(Armed, Active), Confirmed, true, false, Applied},
		{"active read before armed", ev(Active, Armed), Confirmed, true, false, Applied},
		{"entry sent", ev(Armed, Active, Entered), Buying, true, false, Applied},
		{"filled", ev(Armed, Active, Entered, Filled), Held, true, false, Applied},
		{"filled read before entered", ev(Armed, Filled, Entered), Held, false, false, Applied},
		{"bought on price, then confirmed", ev(Armed, Entered, Filled, ConfirmedInTrade), Held, true, false, Applied},
		{"sold", ev(Armed, Entered, Filled, Exit), Closed, false, false, Applied},
		{"dropped", ev(Armed, Dropped), Closed, false, false, Applied},
		{"replaced by a newer call", ev(Armed, Superseded), Closed, false, false, Applied},
		{"and back on the caller's reply", ev(Armed, Superseded, Armed, Active), Confirmed, true, false, Applied},
		{"parked, armed next day", ev(Parked, Armed), Waiting, false, false, Applied},
		{"parked, cancelled", ev(Parked, Dropped), Closed, false, false, Applied},
		{"edit replaces a confirmed call", ev(Armed, Active, Replaced), Waiting, false, false, Applied},
		{"edit replaces a resting order", ev(Armed, Active, Entered, Replaced), Waiting, false, false, Applied},

		// Bought once: only the caller's clear Active buys again.
		{"armed again after a sale", ev(Armed, Entered, Filled, Exit, Armed), Waiting, false, true, Applied},
		{"sold without a fill report", ev(Armed, Entered, Exit, Armed), Waiting, false, true, Applied},
		{"armed again, never bought", ev(Armed, Entered, EntryRefused, Armed), Waiting, false, false, Applied},
		{"armed again after a drop", ev(Armed, Dropped, Armed), Waiting, false, false, Applied},

		// The order filled just before it was withdrawn.
		{"late fill", ev(Armed, Entered, EntryRefused, Filled), Held, false, false, Applied},
		{"late fill sold", ev(Armed, Entered, EntryRefused, Filled, Exit), Closed, false, false, Applied},
		{"late fill of a call armed again", ev(Armed, Entered, EntryRefused, Armed, Filled), Waiting, false, true, Stale},
		{"and its sale", ev(Armed, Entered, EntryRefused, Armed, Filled, Exit), Waiting, false, true, Stale},
		{"fill reported after the sale", ev(Armed, Entered, Exit, Filled), Closed, false, false, Stale},

		// Only EXIT and ENTRY_REFUSED end a trade.
		{"refused edit of a held call", ev(Armed, Entered, Filled, Refused), Held, false, false, Unexpected},
		{"armed again without a sale", ev(Armed, Entered, Filled, Armed), Held, false, false, Unexpected},
		{"active after the end", ev(Armed, Dropped, Active), Closed, false, false, Unexpected},
		{"entered after the end", ev(Armed, Dropped, Entered), Closed, false, false, Unexpected},
		{"note", ev(Armed, "FIRST_TICK"), Waiting, false, false, Note},
	} {
		s, mv := run(c.events...)
		if s.Phase != c.phase || s.Confirmed != c.confirmed || s.Rebuy != c.rebuy {
			t.Errorf("%s: %s confirmed=%v rebuy=%v, want %s %v %v", c.name, s.Phase, s.Confirmed, s.Rebuy, c.phase, c.confirmed, c.rebuy)
		}
		if len(mv) > 0 && mv[len(mv)-1] != c.last {
			t.Errorf("%s: last move %v, want %v", c.name, mv[len(mv)-1], c.last)
		}
	}
}

// An event dated before the call was last armed or closed changes nothing.
func TestStaleByTime(t *testing.T) {
	at := func(n string, sec int) Event { return Event{Name: n, At: t0.Add(time.Duration(sec) * time.Second)} }
	s, mv := run(at(Armed, 0), at(Entered, 1), at(Exit, 5), at(Armed, 6), at(Dropped, 4))
	if s.Phase != Waiting || mv[4] != Stale {
		t.Errorf("drop from before the re-arm: %s, %v", s.Phase, mv[4])
	}
	s, mv = run(at(Armed, 0), at(Dropped, 5), at(Armed, 3))
	if s.Phase != Closed || mv[2] != Stale {
		t.Errorf("arm from before the drop: %s, %v", s.Phase, mv[2])
	}
	// A tick can enter before stratengine reports the ARMED.
	s, mv = run(at(Entered, 1), at(Armed, 2))
	if s.Phase != Buying || mv[1] != Stale {
		t.Errorf("late first ARMED: %s, %v", s.Phase, mv[1])
	}
}

func TestWindow(t *testing.T) {
	until := t0.Add(90 * time.Minute)
	s, _ := run(Event{Name: Armed, At: t0, ArmUntil: until})
	if s.Lapsed(until) || !s.Lapsed(until.Add(time.Second)) {
		t.Error("a waiting call lapses after its window")
	}
	s.Apply(Event{Name: Entered, At: t0.Add(time.Minute)})
	if s.Lapsed(until.Add(time.Hour)) {
		t.Error("a trade does not lapse")
	}
	if !s.Open() || !s.InTrade() {
		t.Error("open and in trade")
	}
}
