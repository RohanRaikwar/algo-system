// Package tgcall holds the states of one Telegram call and the moves
// between them, as told by stratengine's outcome events. It does no I/O.
//
// Today it runs in shadow: tgsignal and stratengine feed it the same
// events they act on and report where it disagrees with their own state.
// Nothing decides a trade from it.
package tgcall

import "time"

// Events that change a call's state (model.TGOutcome.Event). Every other
// event is a note.
const (
	Parked           = "PARKED"
	Armed            = "ARMED"
	Replaced         = "REPLACED"
	Active           = "ACTIVE"
	ConfirmedInTrade = "CONFIRMED_IN_TRADE"
	Entered          = "ENTERED"
	Filled           = "FILLED"
	Exit             = "EXIT"
	EntryRefused     = "ENTRY_REFUSED"
	Dropped          = "DROPPED"
	Refused          = "REFUSED"
	Superseded       = "SUPERSEDED" // a newer call on its contract; the caller's reply arms it again
)

// Phase is where a call stands.
type Phase string

const (
	None      Phase = ""          // published, no event yet
	OnHold    Phase = "parked"    // for the next session
	Waiting   Phase = "waiting"   // armed: for its price or the caller
	Confirmed Phase = "confirmed" // the caller said Active, not bought yet
	Buying    Phase = "buying"    // entry sent
	Held      Phase = "held"      // filled
	Closed    Phase = "closed"
)

// Move is what an event did.
type Move int

const (
	Applied    Move = iota
	Note            // not a state event
	Stale           // about an earlier part of the call's life
	Unexpected      // not allowed from this phase: nothing changed
)

func (m Move) String() string {
	return [...]string{"applied", "note", "stale", "unexpected"}[m]
}

// Event is one outcome of a call.
type Event struct {
	Name     string
	At       time.Time
	ArmUntil time.Time // ARMED, REPLACED: end of the arm window, zero = unknown
}

// State is one call's state. The zero value is a call with no event yet.
type State struct {
	Phase Phase
	// Confirmed: the caller confirmed the call, before or during the trade.
	Confirmed bool
	// Rebuy: bought and sold once, and armed again.
	Rebuy    bool
	ArmUntil time.Time

	armedAt  time.Time
	closedAt time.Time
	bought   bool // filled at least once
	entered  bool // ENTERED or FILLED since last armed
	rearmed  bool // armed again after its end
	unfilled bool // closed by ENTRY_REFUSED: a late FILLED may follow
}

// Open reports whether the call may still trade or is in a trade.
func (s *State) Open() bool { return s.Phase != Closed }

// InTrade reports whether an entry was sent and not ended.
func (s *State) InTrade() bool { return s.Phase == Buying || s.Phase == Held }

// Lapsed reports whether the call was not bought within its arm window.
func (s *State) Lapsed(now time.Time) bool {
	return !s.InTrade() && !s.ArmUntil.IsZero() && now.After(s.ArmUntil)
}

// Apply moves the call by e.
func (s *State) Apply(e Event) Move {
	switch e.Name {
	case Parked:
		if s.InTrade() {
			return Unexpected
		}
		s.Phase, s.Confirmed = OnHold, false
	case Armed, Replaced:
		return s.arm(e)
	case Active:
		switch s.Phase {
		case Closed:
			return s.afterEnd(e)
		case None, OnHold, Waiting:
			s.Phase = Confirmed
		}
		s.Confirmed = true
	case ConfirmedInTrade:
		if !s.InTrade() {
			return Unexpected
		}
		s.Confirmed = true
	case Entered:
		switch s.Phase {
		case Closed:
			return s.afterEnd(e)
		case Held: // its FILLED was read first
		default:
			s.Phase = Buying
		}
		s.entered = true
	case Filled:
		return s.fill()
	case Exit, EntryRefused:
		return s.endTrade(e)
	case Dropped, Refused, Superseded:
		switch {
		case s.Phase == Closed:
			return Stale
		case e.At.Before(s.armedAt):
			return Stale
		case s.InTrade():
			return Unexpected // an edit refused; the trade goes on
		}
		s.close(e.At)
	default:
		return Note
	}
	return Applied
}

func (s *State) arm(e Event) Move {
	switch s.Phase {
	case Held:
		return Unexpected
	case Buying:
		if e.Name == Armed {
			return Stale // the first ARMED, reported after a tick entered
		}
		s.Phase, s.Confirmed = Waiting, false // an edit withdrew the resting entry
	case Closed:
		if e.At.Before(s.closedAt) {
			return Stale
		}
		s.Phase, s.Confirmed, s.rearmed = Waiting, false, true
		s.Rebuy = s.bought
	case Confirmed:
		if e.Name == Replaced {
			s.Phase, s.Confirmed = Waiting, false
		}
	default:
		s.Phase = Waiting
	}
	s.entered, s.unfilled = false, false
	if e.At.After(s.armedAt) {
		s.armedAt = e.At
	}
	if !e.ArmUntil.IsZero() {
		s.ArmUntil = e.ArmUntil
	}
	return Applied
}

func (s *State) fill() Move {
	s.bought = true
	switch {
	case s.Phase == Closed && !s.unfilled:
		return Stale // the trade has ended meanwhile
	case s.priorTrade():
		s.Rebuy = true
		return Stale
	}
	s.Phase, s.entered, s.unfilled = Held, true, false
	return Applied
}

// priorTrade: the call was armed again and not entered since, so a fill or
// sale now is the earlier trade's.
func (s *State) priorTrade() bool {
	return s.rearmed && !s.entered && (s.Phase == Waiting || s.Phase == Confirmed)
}

func (s *State) endTrade(e Event) Move {
	if e.Name == Exit {
		s.bought = true // an order that never filled ends as ENTRY_REFUSED
	}
	switch {
	case s.Phase == Closed || e.At.Before(s.armedAt):
		return Stale
	case s.priorTrade():
		s.Rebuy = s.bought
		return Stale
	}
	s.close(e.At)
	s.unfilled = e.Name == EntryRefused
	return Applied
}

func (s *State) close(at time.Time) { s.Phase, s.closedAt = Closed, at }

// afterEnd is an event of a closed call that needs an open one.
func (s *State) afterEnd(e Event) Move {
	if !e.At.After(s.closedAt) {
		return Stale
	}
	return Unexpected
}
