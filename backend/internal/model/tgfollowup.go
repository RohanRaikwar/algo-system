package model

import (
	"fmt"
	"time"
)

// TGFollowUpAction is what the caller said about an earlier call.
type TGFollowUpAction string

const (
	TGExit      TGFollowUpAction = "exit"       // "exit now", "book profit"
	TGSLHit     TGFollowUpAction = "sl_hit"     // "SL hit"
	TGTargetHit TGFollowUpAction = "target_hit" // "all targets done"
	TGMoveSL    TGFollowUpAction = "move_sl"    // "SL cost", "trail SL 200"
	TGCancel    TGFollowUpAction = "cancel"     // "avoid", "cancel this call"
	// TGActivate is the caller's confirmation of a call: an "Active 🔥"
	// reply, or a price post at the entry (tgsignal trade context). Take
	// the waiting call now. Only strategies that wait for it
	// (STRAT_TG_WAIT_ACTIVE) act on it.
	TGActivate TGFollowUpAction = "activate"
	// TGSetTargets gives the call the targets the LLM read from its
	// message when the pattern read found none (defaults) or fewer.
	TGSetTargets TGFollowUpAction = "set_targets"
	// TGModifyEntry is the caller's new entry for a call not yet bought
	// ("Entry modify 215"), with the targets of the same message if any.
	TGModifyEntry TGFollowUpAction = "modify_entry"
	// TGWaitPrice is the caller's "Wait for price": not at this price. A
	// call not bought waits for the caller's Active; a call bought on
	// price and not confirmed is sold and then waits for the Active.
	TGWaitPrice TGFollowUpAction = "wait_price"
	// TGSafeBook is the caller's advice to take a small profit ("Safe
	// trader can book", "book small profit"): a held trade in profit is
	// sold whole, any other call is left as it is. Not in Closes: read
	// late, it must not act.
	TGSafeBook TGFollowUpAction = "safe_book"
)

// Closes reports an action that ends the call: it sells a held trade and
// drops a waiting call. Such a follow-up is applied at any age within its
// day (stratengine) and kept that long when Redis is away (tgsignal).
func (a TGFollowUpAction) Closes() bool {
	return a == TGExit || a == TGSLHit || a == TGTargetHit || a == TGCancel
}

// TGFollowUp is the caller's message about an earlier call. ReplyToMsgID
// links it to the call: the message replied to, or the call itself when
// tgsignal linked the message through the call's trade context. Without
// it the follow-up acts only when exactly one call is open and Strike
// names it.
type TGFollowUp struct {
	ChatID       int64            `json:"chat_id"`
	MsgID        int              `json:"msg_id"`
	ReplyToMsgID int              `json:"reply_to_msg_id,omitempty"`
	Action       TGFollowUpAction `json:"action"`
	NewSLPaise   int64            `json:"new_sl_paise,omitempty"` // move_sl only
	Targets      []int64          `json:"targets,omitempty"`      // set_targets, modify_entry (paise, ascending)
	// NewEntryPaise is modify_entry's new entry (paise).
	NewEntryPaise int64 `json:"new_entry_paise,omitempty"`
	// ConfirmPricePaise is the premium the caller posted with an activate
	// ("Buy at 121", "Active 215"); 0 when the confirmation names none. A
	// waiting call whose live premium is far below it is not bought.
	ConfirmPricePaise int64     `json:"confirm_price_paise,omitempty"`
	Strike            int64     `json:"strike,omitempty"`
	OptionType        string    `json:"option_type,omitempty"`
	Text              string    `json:"text,omitempty"`
	ReceivedAt        time.Time `json:"received_at"`
	// SentAt is Telegram's send time (1 s resolution); PublishedAt is when
	// tgsignal published this follow-up. Latency stamps only.
	SentAt      time.Time `json:"sent_at,omitzero"`
	PublishedAt time.Time `json:"published_at,omitzero"`
	// RecvLagMS as TGSignal.RecvLagMS.
	RecvLagMS int64 `json:"recv_lag_ms,omitempty"`
	// LateUntil marks a clear exit that reached tgsignal after TG_MAX_AGE:
	// it sells only until then, and only a trade entered before SentAt.
	LateUntil time.Time `json:"late_until,omitzero"`
}

// Late reports an exit that arrived late (LateUntil).
func (f TGFollowUp) Late() bool { return !f.LateUntil.IsZero() }

// CallKey is the TGSignal.Key of the call replied to, "" without a reply.
func (f TGFollowUp) CallKey() string {
	if f.ReplyToMsgID == 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", f.ChatID, f.ReplyToMsgID)
}

// Key identifies the follow-up message.
func (f TGFollowUp) Key() string { return fmt.Sprintf("%d:%d", f.ChatID, f.MsgID) }

// Validate checks the action is known and a stop move names a stop.
func (f TGFollowUp) Validate() error {
	switch f.Action {
	case TGExit, TGSLHit, TGTargetHit, TGCancel, TGActivate, TGWaitPrice, TGSafeBook:
	case TGMoveSL:
		if f.NewSLPaise <= 0 {
			return fmt.Errorf("move_sl without a stop")
		}
	case TGSetTargets:
		if len(f.Targets) == 0 {
			return fmt.Errorf("set_targets without targets")
		}
		if !ascending(f.Targets) {
			return fmt.Errorf("set_targets: targets %v not ascending above 0", f.Targets)
		}
	case TGModifyEntry:
		if f.NewEntryPaise <= 0 {
			return fmt.Errorf("modify_entry without an entry")
		}
		if !ascending(f.Targets) {
			return fmt.Errorf("modify_entry: targets %v not ascending above 0", f.Targets)
		}
	default:
		return fmt.Errorf("action %q", f.Action)
	}
	return nil
}

// TGOutcome is one thing stratengine did with a call, for the review log.
type TGOutcome struct {
	CallKey string    `json:"call_key"` // TGSignal.Key
	Event   string    `json:"event"`    // ARMED, REFUSED, ENTERED, EXIT, DROPPED, ...
	Detail  string    `json:"detail"`
	TS      time.Time `json:"ts"`
	// MS is the time since tgsignal received the call's message, when
	// stratengine knows it (0 = unknown).
	MS int64 `json:"ms,omitempty"`
	// Exchange and Token name the option contract the call was armed on
	// (empty when unknown), for the dashboard's live price.
	Exchange string `json:"exchange,omitempty"`
	Token    string `json:"token,omitempty"`
	// ArmUntil (ARMED, REPLACED) is when the call stops waiting.
	ArmUntil time.Time `json:"arm_until,omitzero"`
	// ExitKind (EXIT): target, stop, caller, eod, manual or other.
	ExitKind string `json:"exit_kind,omitempty"`
}

// ascending reports targets that are above 0 and strictly ascending.
func ascending(t []int64) bool {
	for i, v := range t {
		if v <= 0 || (i > 0 && v <= t[i-1]) {
			return false
		}
	}
	return true
}
