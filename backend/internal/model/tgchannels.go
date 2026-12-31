package model

import (
	"fmt"
	"regexp"
	"strings"
)

// TGChannel is one followed Telegram channel or group, edited from the
// dashboard (TGChannelsKey). Each channel trades as its own strategy.
type TGChannel struct {
	ChatID int64  `json:"chat_id"`
	Title  string `json:"title,omitempty"`
	// Strategy is the trade's strategy name, TG_ + letters/digits/_.
	Strategy string `json:"strategy"`
	// WaitActive: buy only on the caller's confirmation ("Active"), not
	// when the price crosses the entry.
	WaitActive bool `json:"wait_active"`
	// BuyOnPrice: buy when the price reaches the entry, with no caller
	// confirmation, even with STRAT_TG_CONFIRM_ALL. Clears WaitActive.
	BuyOnPrice bool `json:"buy_on_price,omitempty"`
	// EntryCapPaise: the channel's entry cap (premium paise above the
	// call's entry); 0 = the per-index default.
	EntryCapPaise int64 `json:"entry_cap_paise,omitempty"`
	// NoTrail: switch the trail stop off for this channel's trades (the
	// stop no longer follows the best premium; the target ladder stays).
	// Absent = trail on, as STRAT_TG_TRAIL sets it.
	NoTrail bool `json:"no_trail,omitempty"`
	// Paused: keep following (open trades still get their follow-ups) but
	// take no new calls.
	Paused bool `json:"paused,omitempty"`
	// BTST: trade this channel's next-day / BTST / "for tomorrow" calls
	// (park them and arm at the next session's open). Default off: a
	// next-day call on a channel without this is refused, not traded.
	BTST bool `json:"btst,omitempty"`
	// NeedSL / NeedTarget: buy only calls whose stop loss / target the
	// caller gave. One on our default ("SL VIP") waits, unbought, until the
	// caller posts the level. Default off: our defaults are used.
	NeedSL     bool `json:"need_sl,omitempty"`
	NeedTarget bool `json:"need_target,omitempty"`
	// Live: this channel's calls place real Angel orders. Default off
	// (paper). Real money moves only with this AND STRAT_LIVE_ORDERS=true
	// AND a healthy broker session; STRAT_LIVE_STRATEGIES still names
	// channels too. Switching it off never strands an open real trade: its
	// exits still go to the broker.
	Live bool `json:"live,omitempty"`
}

// TGDialog is a channel or group the Telegram account has joined.
type TGDialog struct {
	ChatID int64  `json:"chat_id"`
	Title  string `json:"title"`
	// Channel: a broadcast channel or supergroup (polled); false = basic group.
	Channel bool `json:"channel"`
}

// MaxTGChannelEntryCapPaise is the largest per-channel entry cap (₹50).
const MaxTGChannelEntryCapPaise = 5000

// TGChannelPrefix starts every channel strategy name.
const TGChannelPrefix = "TG_"

var tgStrategyName = regexp.MustCompile(`^TG_[A-Z0-9_]{1,40}$`)

// TGStrategyNameFor is the default strategy name for a channel title:
// "TRADER HIMANSHU" → "TG_TRADER_HIMANSHU". Falls back to TG_<chat id>.
func TGStrategyNameFor(title string, chatID int64) string {
	var b strings.Builder
	under := false
	for _, r := range strings.ToUpper(title) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
			under = false
		case !under && b.Len() > 0:
			b.WriteByte('_')
			under = true
		}
	}
	name := strings.TrimRight(b.String(), "_")
	if len(name) > 40 {
		name = strings.TrimRight(name[:40], "_")
	}
	if name == "" {
		return fmt.Sprintf("%s%d", TGChannelPrefix, chatID)
	}
	return TGChannelPrefix + name
}

// ValidateTGChannels checks a channel list: positive unique chat ids,
// valid unique strategy names (filled from the title when empty).
func ValidateTGChannels(list []TGChannel) ([]TGChannel, error) {
	out := make([]TGChannel, 0, len(list))
	seenChat := map[int64]bool{}
	seenName := map[string]int64{}
	for _, c := range list {
		if c.ChatID <= 0 {
			return nil, fmt.Errorf("chat id %d: must be a positive channel id", c.ChatID)
		}
		if seenChat[c.ChatID] {
			return nil, fmt.Errorf("chat %d listed twice", c.ChatID)
		}
		seenChat[c.ChatID] = true
		c.Title = strings.TrimSpace(c.Title)
		c.Strategy = strings.ToUpper(strings.TrimSpace(c.Strategy))
		if c.Strategy == "" {
			c.Strategy = TGStrategyNameFor(c.Title, c.ChatID)
		}
		if !tgStrategyName.MatchString(c.Strategy) {
			return nil, fmt.Errorf("strategy %q: use TG_ then A-Z, 0-9, _ (max 40)", c.Strategy)
		}
		if other, ok := seenName[c.Strategy]; ok {
			return nil, fmt.Errorf("strategy %s used by chats %d and %d", c.Strategy, other, c.ChatID)
		}
		seenName[c.Strategy] = c.ChatID
		if c.BuyOnPrice {
			c.WaitActive = false
		}
		if c.EntryCapPaise < 0 || c.EntryCapPaise > MaxTGChannelEntryCapPaise {
			return nil, fmt.Errorf("chat %d: entry cap %d paise, use 0 to %d", c.ChatID, c.EntryCapPaise, MaxTGChannelEntryCapPaise)
		}
		out = append(out, c)
	}
	return out, nil
}
