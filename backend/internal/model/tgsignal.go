package model

import (
	"fmt"
	"time"
)

// TGSignal is one option call read from a Telegram group, e.g.
//
//	BUY NIFTY 24500 CE
//	ABOVE 120
//	TARGET 140 / 160
//	SL 100
//
// Prices are option premiums in paise. Targets are the caller's (or the
// defaults, TargetsDefault): the trade sells part at T1 and the rest at
// the last one.
type TGSignal struct {
	ChatID       int64  `json:"chat_id"`
	MsgID        int    `json:"msg_id"`
	Underlying   string `json:"underlying"`  // NIFTY, SENSEX
	Strike       int64  `json:"strike"`      // index points
	OptionType   string `json:"option_type"` // CE or PE
	TriggerPaise int64  `json:"trigger_paise"`
	// EntryHighPaise is the top of the caller's entry range ("Range
	// 175-80" → 18000); 0 = one entry price. The entry LIMIT is the
	// middle of the range plus the cap (strategy capFor).
	EntryHighPaise int64 `json:"entry_high_paise,omitempty"`
	SLPaise        int64 `json:"sl_paise"`
	// SLDefault: the message gave no stop ("Stoploss : PAID"), so SLPaise
	// is the default distance below the trigger (TG_DEFAULT_SL_POINTS, else
	// TG_DEFAULT_SL_PCT).
	SLDefault bool    `json:"sl_default,omitempty"`
	Targets   []int64 `json:"targets,omitempty"` // paise
	// TargetsDefault: the message gave no target, so Targets are
	// TG_DEFAULT_TARGET_POINTS above the trigger.
	TargetsDefault bool      `json:"targets_default,omitempty"`
	Text           string    `json:"text,omitempty"`
	ReceivedAt     time.Time `json:"received_at"`
	// Latency stamps, review only: the Telegram send time (1 s
	// resolution), how long the regex + LLM read took, and when the call
	// was published.
	SentAt      time.Time `json:"sent_at,omitzero"`
	ReadMS      int64     `json:"read_ms,omitempty"`
	PublishedAt time.Time `json:"published_at,omitzero"`
	// RecvLagMS is SentAt → ReceivedAt with the host clock's NTP offset
	// taken out (TGRecvLagMS); 0 = not measured.
	RecvLagMS int64 `json:"recv_lag_ms,omitempty"`
	// Edited marks a call the caller changed after posting: a waiting
	// call takes the new levels, an open trade only a higher stop.
	Edited bool `json:"edited,omitempty"`
	// ForNextDay marks a BTST / "for tomorrow" call: it is parked and armed
	// at the next trading session's open instead of today.
	ForNextDay bool `json:"for_next_day,omitempty"`
	// Source is how the call was read: REGEX, AGREE (regex + LLM),
	// LLM_ONLY. Review only.
	Source string `json:"source,omitempty"`
}

// Side is the position side the call buys (CE → CALL, PE → PUT).
func (s TGSignal) Side() PositionSide {
	if s.OptionType == "PE" {
		return SidePut
	}
	return SideCall
}

// Validate checks the call can be traded: a contract, a trigger and a
// stop below it.
func (s TGSignal) Validate() error {
	switch {
	case s.Underlying == "":
		return fmt.Errorf("no underlying")
	case s.Strike <= 0:
		return fmt.Errorf("no strike")
	case s.OptionType != "CE" && s.OptionType != "PE":
		return fmt.Errorf("option type %q", s.OptionType)
	case s.TriggerPaise <= 0:
		return fmt.Errorf("no entry price")
	case s.SLPaise <= 0:
		return fmt.Errorf("no stop loss")
	case s.SLPaise >= s.TriggerPaise:
		return fmt.Errorf("stop %d not below entry %d", s.SLPaise, s.TriggerPaise)
	case len(s.Targets) > 0 && s.Targets[0] <= s.TriggerPaise:
		return fmt.Errorf("target %d not above entry %d", s.Targets[0], s.TriggerPaise)
	}
	return nil
}

// Key identifies the message, so a repeated delivery is traded once.
func (s TGSignal) Key() string { return TGMsgKey(s.ChatID, s.MsgID) }

// TGMsgKey is "<chat>:<msg>", the key of a Telegram message.
func TGMsgKey(chatID int64, msgID int) string { return fmt.Sprintf("%d:%d", chatID, msgID) }

// TGRecvLagMS is the Telegram send → receive time in ms, with the host
// clock's offset (true time − host clock) taken out of recv. Telegram's
// send time is whole seconds (rounded down), so the true lag is between
// the result − 1000 and the result. At least 1 (0 means not measured).
func TGRecvLagMS(sent, recv time.Time, offset time.Duration) int64 {
	if sent.IsZero() || recv.IsZero() {
		return 0
	}
	return max(1, recv.Add(offset).Sub(sent).Milliseconds())
}

// TGRecvLagRange is the true lag's bounds in ms for a TGRecvLagMS value:
// [lag − 1000 (at least 0), lag].
func TGRecvLagRange(lagMS int64) (lo, hi int64) {
	return max(0, lagMS-1000), lagMS
}
