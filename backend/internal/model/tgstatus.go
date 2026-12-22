package model

import (
	"strconv"
	"time"
)

// TGStatus is the tgsignal service's health for the dashboard.
type TGStatus struct {
	UpdatedAt time.Time        `json:"updated_at"`
	Telegram  TGTelegramStatus `json:"telegram"`
	LLM       TGLLMStatus      `json:"llm"`
	// Verdicts counts today's messages by verdict (SENT, FOLLOW_UP, NOISE, ...).
	Verdicts map[string]int `json:"verdicts"`
	// Reads counts today's published readings per chat (id as a string):
	// read by code (regex or a local format) or only by the LLM. A low
	// code share means the caller writes in a way the regex misses.
	Reads map[string]TGReadCount `json:"reads,omitempty"`
	// Images is the image read of "Calls as images" channels.
	Images *TGImageStatus `json:"images,omitempty"`
	// Learn counts the lexicon shapes learnt from the LLM's reads.
	Learn *TGLearnStatus `json:"learn,omitempty"`
	// Outcomes is how fast stratengine's outcomes reach tgsignal today, nil
	// before the first.
	Outcomes *TGOutcomeLag `json:"outcomes,omitempty"`
	// StateDiffs is how often today the shared call state disagreed with
	// the state a service acts on; StateDiffLast is the newest one.
	StateDiffs    int          `json:"state_diffs"`
	StateDiffLast *TGStateDiff `json:"state_diff_last,omitempty"`
}

// TGStateDiff is one disagreement about a call between the state a service
// acts on (Have) and the shared state machine (Want). Nothing acts on it.
type TGStateDiff struct {
	TS      time.Time `json:"ts"`
	Service string    `json:"service"`
	Call    string    `json:"call"` // TGSignal.Key
	Have    string    `json:"have"`
	Want    string    `json:"want"`
	Event   string    `json:"event,omitempty"` // last event before it
}

// TGOutcomeLag counts today's outcome events and their delay from
// stratengine to tgsignal.
type TGOutcomeLag struct {
	Count     int   `json:"count"`
	LastLagMS int64 `json:"last_lag_ms"`
	MaxLagMS  int64 `json:"max_lag_ms"`
}

// TGLearnStatus counts learnt shapes by state.
type TGLearnStatus struct {
	Learned    int `json:"learned"`
	Candidates int `json:"candidates"`
	Rejected   int `json:"rejected"`
}

// TGLexShape is one post shape tgsignal learns from the LLM's reads
// (canonical words, numbers as "#"): how often the LLM read it as Kind,
// on which IST days, and its state (candidate, learned, rejected).
type TGLexShape struct {
	Shape    string    `json:"shape"`
	Kind     string    `json:"kind"`
	Agree    int       `json:"agree"`
	Disagree int       `json:"disagree"`
	Days     []string  `json:"days"`
	Chats    []int64   `json:"chats"`
	Texts    []string  `json:"texts"` // last 3
	State    string    `json:"state"`
	Why      string    `json:"why,omitempty"` // why rejected
	Updated  time.Time `json:"updated"`
}

// TGLexLearnCmd is the dashboard's veto of a learnt shape: Action
// "reject" (never act on it) or "reset" (count again from zero).
type TGLexLearnCmd struct {
	Shape  string `json:"shape"`
	Action string `json:"action"`
}

// TGImageStatus counts today's image reads: local OCR runs, images not
// read because the queue was full, and images waiting now.
type TGImageStatus struct {
	OCR          bool `json:"ocr"`
	OCRToday     int  `json:"ocr_today"`
	DroppedToday int  `json:"dropped_today"`
	Queue        int  `json:"queue"`
}

// TGReadCount is one chat's published readings today.
type TGReadCount struct {
	Code int `json:"code"`
	LLM  int `json:"llm"`
}

// TGTelegramStatus is the Telegram user session.
type TGTelegramStatus struct {
	Connected bool    `json:"connected"`
	User      string  `json:"user,omitempty"`
	Chats     []int64 `json:"chats"`
	// ChatTitles names the followed chats, keyed by chat id as a string
	// (channels found by the poller's dialog scan; others are missing).
	ChatTitles    map[string]string `json:"chat_titles,omitempty"`
	Since         time.Time         `json:"since,omitzero"`           // connected at
	LastMessageAt time.Time         `json:"last_message_at,omitzero"` // last message from a followed chat
	LastError     string            `json:"last_error,omitempty"`
	// LastPollAt is when Telegram last answered a channel poll; zero with
	// polling off. Connected alone does not show a dead network.
	LastPollAt time.Time `json:"last_poll_at,omitzero"`
	// Channel poll budget: requests a second now (halved after a
	// FLOOD_WAIT), how often a channel with an open call (hot) and one
	// without (cold) is asked, and the last FLOOD_WAIT.
	PollRPS      float64   `json:"poll_rps,omitempty"`
	PollHotMS    int64     `json:"poll_hot_ms,omitempty"`
	PollColdMS   int64     `json:"poll_cold_ms,omitempty"`
	LastFloodAt  time.Time `json:"last_flood_at,omitzero"`
	LastFloodSec int       `json:"last_flood_sec,omitempty"`
}

// TGLLMStatus is the LLM reader.
type TGLLMStatus struct {
	// Service is the llmreader service: "up" (it reads), "down" (tgsignal
	// reads by itself).
	Service     string    `json:"service,omitempty"`
	Enabled     bool      `json:"enabled"`
	Model       string    `json:"model,omitempty"`
	Provider    string    `json:"provider,omitempty"` // the first company's name
	OK          bool      `json:"ok"`                 // last read succeeded
	LastReadAt  time.Time `json:"last_read_at,omitzero"`
	LastError   string    `json:"last_error,omitempty"`
	ReadsToday  int       `json:"reads_today"`
	ErrorsToday int       `json:"errors_today"`
	TokensToday int       `json:"tokens_today"`
	AvgTokens   int       `json:"avg_tokens"`
	// Queue counts reads waiting, by priority (exit, confirm, verify,
	// new, audit, noise); Running the reads in flight.
	Queue   map[string]int `json:"queue,omitempty"`
	Running int            `json:"running"`
	// BudgetTokens is what all providers have left this minute, -1 = no
	// budget set. Providers counts the LLM APIs/keys in use.
	BudgetTokens  int    `json:"budget_tokens"`
	ProviderInUse string `json:"provider_in_use,omitempty"`
	Providers     int    `json:"providers,omitempty"`
	// Health is each provider's reads since start: failures, bad replies
	// (schema, cut off, not JSON), average ms, hedges won, and whether it
	// is skipped for too many bad replies.
	Health []TGLLMProviderStatus `json:"health,omitempty"`
}

// TGLLMProviderStatus is one LLM provider's health.
type TGLLMProviderStatus struct {
	Name      string `json:"name"`
	Reads     int    `json:"reads"`
	Fails     int    `json:"fails"`
	Bad       int    `json:"bad"`
	AvgMS     int64  `json:"avg_ms"`
	HedgeWins int    `json:"hedge_wins,omitempty"`
	Sick      bool   `json:"sick,omitempty"`
	// DayTokens: tokens used in the last 24 h; DayLimit: the provider's
	// tokens-per-day limit, 0 = unknown.
	DayTokens int `json:"day_tokens,omitempty"`
	DayLimit  int `json:"day_limit,omitempty"`
	// DayReqsLeft of DayReqLimit requests a day, limit 0 = unknown.
	DayReqsLeft int `json:"day_reqs_left"`
	DayReqLimit int `json:"day_req_limit,omitempty"`
	// LimitedUntil: it rests until then: a limit is used up, or its key,
	// credit or model was refused (LastError).
	LimitedUntil time.Time `json:"limited_until,omitzero"`
	LastError    string    `json:"last_error,omitempty"` // kind of the last failure
	// Down: why the company cannot be used (key refused, model unknown, …);
	// tried again every minute.
	Down string `json:"down,omitempty"`
}

// TGMessageView is one message read, as the dashboard shows it.
type TGMessageView struct {
	ChatID  int64     `json:"chat_id"`
	MsgID   int       `json:"msg_id"`
	ReplyTo int       `json:"reply_to,omitempty"`
	Edited  bool      `json:"edited,omitempty"`
	SentAt  time.Time `json:"sent_at"`
	Text    string    `json:"text"`
	English string    `json:"english,omitempty"` // the LLM's English reading
	Verdict string    `json:"verdict"`
	Reason  string    `json:"reason,omitempty"`
	Summary string    `json:"summary,omitempty"` // what was read: "BUY NIFTY 22800PE above 172 SL 166"
	Outcome string    `json:"outcome,omitempty"` // filled by the gateway from TGOutcomesKey
	// CallMsgID is the call a follow-up or context message is about
	// (0 = none, or the message is the call itself).
	CallMsgID int `json:"call_msg_id,omitempty"`
	// ReceivedAt and ReadMS time the read: receipt and regex + LLM
	// duration. Timeline is what stratengine did, with ms since receipt
	// (filled by the gateway from TGTimelineKey).
	ReceivedAt time.Time `json:"received_at,omitzero"`
	ReadMS     int64     `json:"read_ms,omitempty"`
	// RecvLagMS as TGSignal.RecvLagMS.
	RecvLagMS int64     `json:"recv_lag_ms,omitempty"`
	Timeline  []TGStage `json:"timeline,omitempty"`
}

// TGStage is one step of a call after it was read: ms after receipt
// (0 = unknown), when it happened and what it was. Rows written before TS
// and Detail existed carry only Event and MS.
type TGStage struct {
	Event  string    `json:"event"`
	MS     int64     `json:"ms"`
	TS     time.Time `json:"ts,omitzero"`
	Detail string    `json:"detail,omitempty"`
	// Exchange and Token: the call's option contract, when known.
	Exchange string `json:"exchange,omitempty"`
	Token    string `json:"token,omitempty"`
	// ExitKind as TGOutcome.ExitKind.
	ExitKind string `json:"exit_kind,omitempty"`
}

// Key is the message's TGSignal/TGFollowUp key.
func (m TGMessageView) Key() string { return TGMsgKey(m.ChatID, m.MsgID) }

// TGHistoryDays is how long the dashboard keeps each group's trade
// messages, call outcomes and timelines; TGChatMessagesKept caps one
// group's list.
const (
	TGHistoryDays      = 7
	TGChatMessagesKept = 500
)

// TGChatMessagesKey is chat's trade-message list.
func TGChatMessagesKey(chat int64) string {
	return TGChatMessagesKeyPrefix + strconv.FormatInt(chat, 10)
}

// TGTradeVerdict reports a message that belongs to a group's trade
// history: a call, a follow-up, a trade-context reply, or a call refused
// or disputed. Noise, skipped and old messages do not.
func TGTradeVerdict(v string) bool {
	switch v {
	case "SENT", "FOLLOW_UP", "CONTEXT", "REFUSED", "DISAGREE", "AUDIT_DISAGREE", "AMBIGUOUS_EXIT", "LATE_EXIT", "LLM_STALE", "ERROR":
		return true
	}
	return false
}
