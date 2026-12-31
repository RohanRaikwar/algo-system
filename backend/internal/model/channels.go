package model

// Redis channel and key names shared between processes.
//
// The five services talk only through Redis, so these names are the wire
// contract. Every "pub:", "cmd:" and "config:" name lives here; a test
// (channels_literal_test.go) fails on such a literal anywhere else under
// internal/. A channel the browser sees must also be in the gateway's
// dynamicPubSubPatterns (internal/gateway/pubsub.go).
//
// Full-state channels come with a snapshot key holding the same payload: the
// key serves REST and SNAPSHOT after a reconnect, the channel pushes changes.

// Market data (store/redis). Dynamic suffixes are added by the publisher.
const (
	TickChannelPrefix   = "pub:tick:"    // + exchange:token
	CandleChannelPrefix = "pub:candle:"  // + <tf>s:exchange:token (internal only)
	IndChannelPrefix    = "pub:ind:"     // + name:<tf>s:exchange:token
	AnalystChannelPref  = "pub:analyst:" // + state | levels | breakout | reversal
	TickChannelPattern  = TickChannelPrefix + "*"
	MarketStateChannel  = "pub:market:state" // internal only: "open" / "closed"
	MarketStateKey      = "market:state"
	CandleChannelAll    = CandleChannelPrefix + "*"
	Candle1sChannelPref = CandleChannelPrefix + "1s:"
)

// stratengine dashboard state, forwarded to the browser.
const (
	SignalChannel = "pub:signal" // no key; the gateway keeps a replay ring

	OrdersChannel = "pub:orders"
	OrdersKey     = "orders:live"

	PnLChannel = "pub:pnl"
	PnLKey     = "pnl:summary"

	RefusedChannel = "pub:refused"
	RefusedKey     = "refused:state"

	// OptChainContractsKey lists each index's option chain contracts
	// (nearest expiry, ATM ± N strikes) by index key, written by stratengine
	// with no subscription. Key only; the gateway adds prices on request.
	OptChainContractsKey = "optchain:contracts"
	// OptChainQuoteKeyPrefix + index key caches the gateway's priced chain
	// for a few seconds, so many viewers cost one broker quote call.
	OptChainQuoteKeyPrefix = "optchain:quote:"
	// OptionCandlesKeyPrefix + "<EXCH>:<token>" holds one clicked option's
	// 1m history (JSON), fetched on demand and kept OPTION_HISTORY_TTL (1 day).
	OptionCandlesKeyPrefix = "optcandles:"
)

// stratengine → exitwatch, internal only.
const (
	PosContextChannel = "pub:poscontext"
	PosContextKey     = "poscontext:latest"
)

// analyst (and exitwatch reversal), forwarded under pub:analyst:*.
const (
	AnalystStateChannel    = AnalystChannelPref + "state"
	AnalystStateKey        = "analyst:state:latest"
	AnalystLevelsChannel   = AnalystChannelPref + "levels"
	AnalystLevelsKey       = "analyst:levels:latest"
	AnalystBreakoutChannel = AnalystChannelPref + "breakout"
	AnalystBreakoutKey     = "analyst:breakout:latest"
	AnalystSummaryKey      = "analyst:summary:latest" // key only, never published
	ReversalChannel        = AnalystChannelPref + "reversal"
	ReversalKey            = "analyst:reversal:latest"
)

// Commands between services, internal only.
const (
	// ExitRequestChannel carries exitwatch's requests to close a position
	// (stratengine acts on them for the strategies it allows).
	ExitRequestChannel = "cmd:exitwatch:exit"

	// PositionCommandChannel carries the dashboard's hand edits of an open
	// paper position: move its stop/target or exit it (gateway →
	// stratengine).
	PositionCommandChannel = "cmd:position"

	// IPCheckChannel asks stratengine to test whether Angel takes order
	// requests from this server's IP (gateway → stratengine, no payload).
	// It sends no order.
	IPCheckChannel = "cmd:ipcheck"

	// TGSignalChannel carries option calls parsed from Telegram group
	// messages (tgsignal → stratengine), payload TGSignal.
	TGSignalChannel = "cmd:tgsignal"
	// ServerIPKey keeps stratengine's last outgoing public IP
	// (metrics.ServerIPSnapshot), so a change is noticed after a restart.
	ServerIPKey = "stratengine:serverip"
	// TGPrepareChannel names a call tgsignal read but still checks with the
	// LLM, payload TGSignal: stratengine streams its contract and reads its
	// past candles meanwhile. Never a trade; a lost message only costs time.
	TGPrepareChannel = "cmd:tgprepare"
	// LLMReadChannel carries tgsignal's LLM reads to the llmreader service;
	// LLMReplyChannel its answers; LLMStatusChannel its sign of life, twice
	// a second. A lost message is safe: tgsignal then reads by itself.
	LLMReadChannel   = "cmd:llmread"
	LLMReplyChannel  = "cmd:llmread:reply"
	LLMStatusChannel = "cmd:llmread:status"
	// TGFollowUpChannel carries the caller's replies to a call ("exit",
	// "SL hit", "SL cost") read by the LLM (tgsignal → stratengine),
	// payload TGFollowUp.
	TGFollowUpChannel = "cmd:tgfollowup"
	// TGSignalStream and TGFollowUpStream carry the same payloads as the
	// two channels above, durably (Redis Streams, field "p"): stratengine
	// reads them from the last id it applied (…LastKey), so a restart or
	// a dropped connection loses no call or exit.
	TGSignalStream          = "stream:tgsignal"
	TGFollowUpStream        = "stream:tgfollowup"
	TGSignalStreamLastKey   = "stream:tgsignal:last"
	TGFollowUpStreamLastKey = "stream:tgfollowup:last"
	// TGEventStream carries calls and follow-ups together in the order they
	// were sent, payload TGEvent, so a cancel is never read before its call.
	// The two streams above are still written, for a switch back
	// (STRAT_TG_EVENTS=off).
	TGEventStream        = "stream:tgevents"
	TGEventStreamLastKey = "stream:tgevents:last"
	// TGPollPosKey holds how far tgsignal has read each Telegram channel
	// (hash: chat id → position), to fetch what was posted while it was down.
	TGPollPosKey = "tgsignal:pollpos"
	// TGOutcomeChannel reports what stratengine did with each call
	// (armed, entered, exited, refused) back to tgsignal's review log,
	// payload TGOutcome.
	TGOutcomeChannel = "cmd:tgsignal:outcome"
	// TGOutcomeStream carries the same outcomes, in order and kept, for
	// tgsignal; TGOutcomeStreamLastKey is the last id it applied. The
	// channel stays for the phone notifications.
	TGOutcomeStream        = "stream:tgoutcome"
	TGOutcomeStreamLastKey = "stream:tgoutcome:last"
	// TGStateDiffsKey is a list of the last TGStateDiffsMax TGStateDiff:
	// where the shared call state (internal/tgcall, in shadow) disagrees
	// with the state a service acts on.
	TGStateDiffsKey = "tgsignal:statediffs"
	TGStateDiffsMax = 500
	// TGPendingExitsKey holds the callers' exits whose position is not
	// closed yet (hash, stratengine's tgExit), sent again after a restart.
	TGPendingExitsKey = "tgsignal:pendingexits"
	// TGStatusKey holds tgsignal's health (model.TGStatus), refreshed every
	// 15s with a 60s expiry: a missing key means tgsignal is not running.
	// TGMessagesKey is a list of the latest messages read (model.TGMessageView,
	// newest first); TGOutcomesKey a hash of call key → outcome lines;
	// TGTimelineKey a hash of call key → JSON []model.TGStage. The gateway
	// serves them at /api/telegram. Keys only.
	TGStatusKey   = "tgsignal:status"
	TGMessagesKey = "tgsignal:messages"
	TGOutcomesKey = "tgsignal:outcomes"
	TGTimelineKey = "tgsignal:timeline"
	// TGChatMessagesKeyPrefix + chat id is one chat's trade messages
	// (calls, follow-ups, trade context, refused; not noise), newest
	// first, at most TGChatMessagesKept and TGHistoryDays old: the
	// dashboard's per-group history. Use TGChatMessagesKey.
	TGChatMessagesKeyPrefix = "tgsignal:messages:"
	// TGPositionKey holds TELEGRAM_SIGNAL's open trade (strategy.TGPosition)
	// so a stratengine restart keeps the call's stop. Key only. A channel
	// strategy (TG_VIKASH, …) uses TGPositionKeyFor.
	TGPositionKey = "tgsignal:position"
	// TGArmsKey holds TELEGRAM_SIGNAL's calls still waiting to enter
	// ([]strategy.TGArm), so a restart keeps a call waiting for Active.
	// A channel strategy uses TGArmsKeyFor.
	TGArmsKey = "tgsignal:arms"
	// TGNextDayKey holds BTST / "for tomorrow" calls parked until the next
	// trading session's open (hash keyed by call.Key(), value the TGSignal
	// JSON), so a restart keeps them and they arm next morning.
	TGNextDayKey = "tgsignal:nextday"
	// TGChannelsKey holds the followed Telegram channels ([]TGChannel,
	// JSON), edited from the dashboard; TGChannelsChannel announces a
	// change (gateway → tgsignal, stratengine), payload the same list.
	// TGDialogsKey holds the channels/groups the Telegram account has
	// joined ([]TGDialog), refreshed by tgsignal, for the "add" picker.
	TGChannelsKey     = "tgsignal:channels"
	TGChannelsChannel = "cmd:tgchannels"
	TGDialogsKey      = "tgsignal:dialogs"
	// TGLexLearnKey holds the shapes tgsignal learnt from the LLM's reads
	// (hash: shape → TGLexShape JSON); TGLexLearnChannel carries the
	// dashboard's veto (TGLexLearnCmd, gateway → tgsignal).
	TGLexLearnKey     = "tgsignal:lexlearn"
	TGLexLearnChannel = "cmd:tglexlearn"
	// TGLLMVersionKey is the version of the LLM settings last saved on the
	// dashboard. The settings hold keys, so they are in MEGA only (llmconf);
	// tgsignal and llmreader read them there when this number grows.
	TGLLMVersionKey = "tgsignal:llmversion"

	// TradingConfigChannel announces a dashboard config change stored in
	// TradingConfigKey (gateway → stratengine).
	TradingConfigChannel = "cmd:config_update"
	TradingConfigKey     = "trading:config"

	// ExitPolicyReloadChannel reloads the exit policy. No service publishes
	// it; an operator does (redis-cli PUBLISH).
	ExitPolicyReloadChannel = "cmd:exitpolicy:reload"

	// SubscribeTokenChannel asks mdengine to subscribe extra tokens
	// (stratengine → mdengine).
	SubscribeTokenChannel = "cmd:subscribe_token"

	// OptionLeaseChannel keeps one option contract streaming while a
	// dashboard chart shows it (gateway → mdengine). Each message renews a
	// lease; mdengine unsubscribes OPTION_LIVE_LINGER after the last one,
	// never a token stratengine subscribed.
	OptionLeaseChannel = "cmd:option_lease"

	// IndicatorConfigChannel pushes indicator config (gateway → indengine).
	IndicatorConfigChannel = "config:indicators"
)

// TGPositionKeyFor is the saved-trade key of a Telegram strategy:
// TGPositionKey for TELEGRAM_SIGNAL, "tgsignal:position:<NAME>" for a
// channel strategy.
// TGAsideKeyFor is the key of a Telegram strategy's waiting calls that a
// newer call on their contract replaced ([]strategy.TGArm). Apart from
// TGArmsKeyFor, so no build restores them as waiting.
func TGAsideKeyFor(name string) string { return "tgsignal:superseded:" + name }

// TGArmsKeyFor is the saved waiting-calls key of a Telegram strategy.
func TGArmsKeyFor(name string) string {
	if name == "" || name == "TELEGRAM_SIGNAL" {
		return TGArmsKey
	}
	return TGArmsKey + ":" + name
}

func TGPositionKeyFor(name string) string {
	if name == "" || name == "TELEGRAM_SIGNAL" {
		return TGPositionKey
	}
	return TGPositionKey + ":" + name
}
