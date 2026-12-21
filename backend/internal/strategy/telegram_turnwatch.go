package strategy

import (
	"fmt"
	"time"

	"trading-systemv1/internal/model"
)

// Turn-up watch (STRAT_TG_TURN_WATCH). A range call ("Buy 84-86") is not
// bought the instant the premium touches the range: the strategy watches the
// option's own 1-second candle closes and buys only on the up-turn off the
// base — the "down → base → up" shape — so a premium crashing through the
// range is not caught like a falling knife. Direction is read from the live
// fast tick feed the strategy already receives in OnTick; the base is the
// lowest 1s close seen, and the turn is turnMoves consecutive rising 1s
// closes back inside the range. A premium already rising above the range top
// buys with the per-index cap instead of the range-top cap (WideCap), so a
// fast riser fills instead of resting unfillable above the range.

// turnMoves is how many consecutive rising 1s closes confirm the up-turn.
const turnMoves = 5

// rangeCall reports whether c is a range call ("Range 175-80"): its entry high
// is above its trigger.
func rangeCall(c model.TGSignal) bool {
	return c.EntryHighPaise > c.TriggerPaise
}

// turnWindow is how long the watch looks for the turn before the call is
// dropped.
func (s *TelegramSignal) turnWindow() time.Duration {
	if s.cfg.TurnWindow > 0 {
		return s.cfg.TurnWindow
	}
	return 10 * time.Minute
}

// startWatch puts arm a into the turn-up watch, seeding the base at the first
// premium seen. The watch deadline is anchored here (the trigger): at arm for a
// buy-on-price call, at the caller's Active for a wait-for-Active call, so it
// never kills a call before its caller acts.
func (s *TelegramSignal) startWatch(a *TGArm, price int64, now time.Time) {
	a.WatchTurn = true
	a.WatchLow = price
	a.UpMoves = 0
	a.LastSecClose = 0
	a.WatchSec = 0
	a.WatchClose = 0
	a.WatchUntil = now.Add(s.turnWindow())
	s.event(a.Call.Key(), "WATCH_TURN", fmt.Sprintf("watching for the down→base→up turn until %s (premium %d, range %d-%d)",
		a.WatchUntil.Format("15:04:05"), price, a.Call.TriggerPaise, a.Call.EntryHighPaise))
}

// turnTick drives the watch for arm a (index i in s.arms) on one live tick. It
// buckets ticks into 1-second closes, tracks the base and rising closes, and
// returns a BUY signal on the confirmed turn; nil otherwise. It drops the call
// (removing it from s.arms) when the watch window ends with no turn. The caller
// holds s.mu.
func (s *TelegramSignal) turnTick(a *TGArm, price int64, now time.Time, i int) *Signal {
	a.Seen, a.Last = true, price
	if price > a.Call.SLPaise {
		a.AboveSL = true
	}

	if !now.Before(a.WatchUntil) {
		s.drop(*a, fmt.Sprintf("no turn-up within the watch window (premium %d, base %d)", price, a.WatchLow))
		s.arms = append(s.arms[:i], s.arms[i+1:]...)
		return nil
	}

	// Bucket into 1-second candles: the last price in a second is its close.
	sec := now.Unix()
	switch {
	case a.WatchSec == 0: // first tick of the watch
		a.WatchSec, a.WatchClose = sec, price
		return nil
	case sec == a.WatchSec: // same second: update the running close
		a.WatchClose = price
		return nil
	}
	// A new second began: the previous second's candle closed at a.WatchClose.
	closed := a.WatchClose
	a.WatchSec, a.WatchClose = sec, price
	return s.turnClose(a, closed, now)
}

// turnClose folds one finished 1-second close into the base / rising-close
// state and returns a BUY signal when the turn is confirmed. The caller holds
// s.mu.
func (s *TelegramSignal) turnClose(a *TGArm, c int64, now time.Time) *Signal {
	if a.LastSecClose == 0 { // first finished candle: just seed, no move yet
		a.LastSecClose = c
		if c < a.WatchLow {
			a.WatchLow = c
		}
		return nil
	}
	switch {
	case c < a.WatchLow: // new low: still falling, the base moves down
		a.WatchLow = c
		a.UpMoves = 0
	case c > a.LastSecClose: // rising
		a.UpMoves++
	default: // flat / down
		a.UpMoves = 0
	}
	a.LastSecClose = c

	// The turn: turnMoves rising closes, at or above the call's entry. A close
	// above the range top is a riser → buy with the per-index cap (WideCap);
	// a close back inside the range → buy at the range-top cap.
	if a.UpMoves >= turnMoves && c >= a.Call.TriggerPaise {
		a.WideCap = c > a.Call.EntryHighPaise
		a.WatchTurn = false
		s.event(a.Call.Key(), "TURN_UP", fmt.Sprintf("premium %d, base %d, %d rising 1s closes%s",
			c, a.WatchLow, a.UpMoves, wideNote(a.WideCap)))
		return s.enter(*a, c, now)
	}
	return nil
}

func wideNote(wide bool) string {
	if wide {
		return " (above range, index cap)"
	}
	return ""
}
