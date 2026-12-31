package tgsignal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"trading-systemv1/internal/llmconf"
	"trading-systemv1/internal/model"
)

// LLMResult is the model's reading of one message. Prices are strings
// ("191.00") so no float reaches the money path; toPaise converts them.
type LLMResult struct {
	English    string   `json:"english"` // the message in plain English, written first
	Kind       string   `json:"kind"`    // new_call | follow_up | noise
	Underlying string   `json:"underlying"`
	Strike     int64    `json:"strike"`
	OptionType string   `json:"option_type"` // CE | PE | ""
	Trigger    string   `json:"trigger"`
	SL         string   `json:"sl"`
	Targets    []string `json:"targets"`
	Action     string   `json:"action"` // follow_up: activate | exit | sl_hit | target_hit | move_sl | set_targets | modify_entry | cancel | none
	NewSL      string   `json:"new_sl"`
	// AboutCall: with a trade context, the message is about that call.
	AboutCall  bool   `json:"about_call"`
	Confidence string `json:"confidence"` // high | medium | low
	Timing     string `json:"timing"`     // today | tomorrow (BTST / next-day entry)
	Reason     string `json:"reason"`
	// Usage is the request's token count (set by the reader, not the model).
	Usage Usage `json:"-"`
	// rate is the provider's rate-limit state after the request, if sent.
	rate rateInfo
	// slDefault: SL was missing and set by llmWithDefaultSL.
	slDefault bool
	// Timing, set by the scheduler: wait in the queue, time at the API,
	// and the provider that answered.
	QueueMS  int64  `json:"queue_ms,omitempty"`
	APIMS    int64  `json:"api_ms,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// rateInfo is a provider's token budget as its response headers state it.
type rateInfo struct {
	ok              bool
	remainingTokens int
	reset           time.Duration // until the token budget is full again
	// Requests per day: the limit and what is left; limit 0 = not stated.
	dayReqLimit, dayReqLeft int
}

// rateError is a request the provider refused for now (429, 5xx, network):
// the scheduler tries again, on another provider or after wait.
type rateError struct {
	wait time.Duration
	rate rateInfo
	err  error
	// A per-day 429: dayWait is when the provider takes a read again, 0 =
	// not a daily limit. dayLimit and dayUsed are tokens (Groq "TPD"); a
	// request limit ("RPD") is in rate.dayReqLimit.
	dayLimit, dayUsed int
	dayWait           time.Duration
	limited           bool // a 429, not an outage
	// stated is how long a 429 said to wait, 0 = it did not say.
	stated  time.Duration
	refused string // key refused, no credit or model gone: why
}

func (e *rateError) Error() string { return e.err.Error() }
func (e *rateError) Unwrap() error { return e.err }

// readRate reads Groq/OpenAI rate-limit headers. Groq's token headers count
// the minute and its request headers the day; elsewhere requests may count
// the minute, so they are read only from Groq (reqsPerDay).
func readRate(h http.Header, reqsPerDay bool) rateInfo {
	var r rateInfo
	if reqsPerDay {
		limit, err1 := strconv.Atoi(h.Get("x-ratelimit-limit-requests"))
		left, err2 := strconv.Atoi(h.Get("x-ratelimit-remaining-requests"))
		if err1 == nil && err2 == nil && limit > 0 {
			r.dayReqLimit, r.dayReqLeft = limit, left
		}
	}
	n, err := strconv.Atoi(h.Get("x-ratelimit-remaining-tokens"))
	if err != nil {
		return r
	}
	r.ok, r.remainingTokens = true, n
	if d, err := time.ParseDuration(h.Get("x-ratelimit-reset-tokens")); err == nil {
		r.reset = d
	}
	return r
}

// Call converts a new_call reading into a TGSignal (without message ids).
func (r LLMResult) Call() model.TGSignal {
	s := model.TGSignal{
		Underlying:   normalizeUnderlying(r.Underlying),
		Strike:       r.Strike,
		OptionType:   strings.ToUpper(r.OptionType),
		TriggerPaise: toPaise(cleanPrice(r.Trigger)),
		SLPaise:      toPaise(cleanPrice(r.SL)),
		SLDefault:    r.slDefault,
		ForNextDay:   r.Timing == "tomorrow",
	}
	for _, t := range r.Targets {
		if p := toPaise(cleanPrice(t)); p > 0 {
			s.Targets = append(s.Targets, p)
		}
	}
	return s
}

// FollowUp converts a follow_up reading (without message ids).
func (r LLMResult) FollowUp() model.TGFollowUp {
	f := model.TGFollowUp{
		Action:     model.TGFollowUpAction(r.Action),
		NewSLPaise: toPaise(cleanPrice(r.NewSL)),
		Strike:     r.Strike,
		OptionType: strings.ToUpper(r.OptionType),
	}
	if f.Action == model.TGModifyEntry {
		// No entry read: the targets alone count, as set_targets.
		if f.NewEntryPaise = toPaise(cleanPrice(r.Trigger)); f.NewEntryPaise <= 0 {
			f.Action = model.TGSetTargets
		}
	}
	if f.Action == model.TGSetTargets || f.Action == model.TGModifyEntry {
		for _, t := range r.Targets {
			if p := toPaise(cleanPrice(t)); p > 0 && (len(f.Targets) == 0 || p > f.Targets[len(f.Targets)-1]) {
				f.Targets = append(f.Targets, p)
			}
		}
	}
	return f
}

var rePrice = regexp.MustCompile(`\d+(?:\.\d+)?`)

// cleanPrice keeps the first number of "₹191.00" or "191".
func cleanPrice(s string) string { return rePrice.FindString(s) }

// CallReader reads one message. contextText is the message it replies
// to, or a trade context block (starting with ctxHeader), or "".
type CallReader interface {
	Read(ctx context.Context, text, contextText string) (LLMResult, error)
}

// The system prompt teaches the model this group's style; examples are
// real messages from the group. It is the bulk of every request, so each
// read gets only the parts it can need (systemPromptFor).
const (
	promptHead = `Extract trade instructions from an Indian options Telegram group (Hinglish) as JSON.
First write "english": the message in plain English, at most 15 words. Then decide every other field from that English meaning.`

	promptNewCall = `kind new_call: a NEW option buy, even if it also says "Wait for entry", "Candle closing ka wait karna" or has a disclaimer. "BUY NIFTY PE 22750" = strike 22750, PE (CALL=CE, PUT=PE). "Near Above 191"/"above 191"/"@191" -> trigger "191". "Stop Loss ₹182"/"SL 182" -> sl "182"; "SL 15 point" -> sl = trigger-15. targets: all target prices in order, skip 1st/2nd words. Prices are premiums, never the strike. "ENTRY PRICE ➖ 50" -> trigger "50" (a call even without the word BUY). "Range 175-80"/"Range 175-180" (buy between 175 and 180) -> trigger "175", the low end. "Watch Above 390" -> a call, trigger "390". "Stoploss : PAID"/"SL paid"/"SL VIP" (stop kept for paid or VIP members) -> sl "" and does not lower confidence; "TGT VIP"/"Target paid" -> targets [] and does not lower confidence; numbered "Target 1 60, Target 2 80" -> targets ["60","80"]. Two different contracts, levels for tomorrow, or a missing entry -> confidence "low". timing: "tomorrow" when the call is BTST / "for tomorrow" / a next-day entry (not to be bought today), else "today".`

	// promptNewCallShort stands in for promptNewCall where a new call is
	// unlikely (a message in a call's thread).
	promptNewCallShort = `kind new_call: only a message that posts a NEW contract with its own entry: fill underlying, strike, option_type (CALL=CE, PUT=PE), trigger, sl, targets (premiums, never the strike).`

	promptFollowUp = `kind follow_up: about an earlier call (reply text or trade context given).
- activate: the caller says the call is live now: "Active", "Active 🔥", "entry active", "entry done", "abhi le lo", "entry le lo". Not: "active hone ka wait karna", "abi active nhi hua", "wait for entry" (those are noise). Not: only an index name and "entry", "trade" or "call" ("Nifty entry", "Sensex trade"): that announces the next call (noise).
- exit: "exit", "ctc exit", "close", "book full profit", "niklo", "jaldi niklo", "nikal jao", "bahar aa jao", "exit kar do". An exit needs no price: English "get out"/"exit"/"close" about the call = exit. "Exit 28-29", "Exit at 29", "exit near 30" = exit (the price is where the caller gets out; get out now).
- safe_book: the caller advises safe traders to get out or to take a small profit now: "Safe trader can book", "Safe trade book small profit, and safe day", "Safe trader exit kar sakte h". Not exit. Not: part of the lots ("half book", "Kuchh profit book kar lena") or a result ("profit booked 120"): noise.
- sl_hit: "Sl hit", "Trailing sl hit"
- target_hit: "All target done". One numbered target ("First TG done ✅", "2nd target hit", "T1 done") is NOT target_hit: it is noise (the trade rides on to the later targets).
- move_sl: "Sl ctc kar lena"/"SL cost" -> new_sl = the call's entry; "sl 112 par le aao" -> new_sl "112"; no price -> new_sl ""
- set_targets: the caller gives the call's targets, new or more: "TGT 140/160", "target 180 rakho", "next target 220" -> targets ["140","160"] (premiums in order). A target reached ("140 done", "target hit") is not set_targets.
- modify_entry: the caller changes the entry of a call not yet active: "Entry modify 215", "new entry 215", "entry change 215" -> trigger "215", and the targets of the same message in targets ("Entry modify 215 TG 225/250/280" -> trigger "215", targets ["225","250","280"]).
- cancel: "avoid", "cancel", "skip"
Emojis are hints, not orders; a hint line explains them. Read them with the call's state: "✅" or "🎯" alone on a bought call after a target price = target_hit; "😵"/"☠" alone on a bought call = sl_hit; "❌"/"🛑" alone on a waiting call = cancel; "🔥"/"🚀" = price running (noise). When unsure, noise.`

	// promptFollowUpShort stands in for promptFollowUp when the message
	// is itself a call.
	promptFollowUpShort = `kind follow_up: a message about an earlier call (exit, stop moved, target hit, cancel).`

	promptNoise = `kind noise: messages with no call or follow-up: price ticks "193🔥"/"55 ✅", result recaps "280 To 400"/"70 ➜ 150 Target HIT", a lone "wait for entry", "not active yet", "First target done", "Abi ctc h", partial booking "Kuchh profit book kar lena", "Only risky traders", sizing "Buy 1/2 lots only", commentary "Trade reverse from support", promotions, gold/forex.`

	promptContext = `Trade context: it shows the call, our state and the earlier messages about it. Read the new message in that context. about_call: true if the new message is about that call, false if about something else (another contract, promotion, chat). Many callers post follow-ups as new messages, not replies: when the new message replies to nothing and names no other contract, it is about this call (the chat's latest open call).`

	promptTail = `about_call: false when no trade context is given.
Unused: "" strings, 0 strike, [] targets, action "none". confidence "high" only if every needed field is explicit. reason: few words.`
)

// llmSystemPrompt is the whole prompt (any message).
var llmSystemPrompt = joinPrompt(promptHead, promptNewCall, promptFollowUp, promptNoise, promptContext, promptTail)

// Smaller prompts: a message the regex reads as a call (its check), and a
// message in a call's trade context.
var (
	llmCallPrompt    = joinPrompt(promptHead, promptNewCall, promptFollowUpShort, promptNoise, promptTail)
	llmContextPrompt = joinPrompt(promptHead, promptNewCallShort, promptFollowUp, promptNoise, promptContext, promptTail)
)

func joinPrompt(parts ...string) string { return strings.Join(parts, "\n\n") }

// systemPromptFor picks the prompt a read needs: the context prompt for a
// message read with its trade context, the call prompt for a message the
// regex reads as a call, else the whole prompt.
func systemPromptFor(text, contextText string) string {
	switch {
	case strings.HasPrefix(contextText, ctxHeader):
		return llmContextPrompt
	case contextText == "" && isCall(text):
		return llmCallPrompt
	}
	return llmSystemPrompt
}

// llmSchema is the strict JSON schema of LLMResult.
var llmSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"english", "kind", "underlying", "strike", "option_type", "trigger", "sl", "targets", "action", "new_sl", "about_call", "confidence", "timing", "reason"},
	"properties": map[string]any{
		"english":     map[string]any{"type": "string"},
		"kind":        map[string]any{"type": "string", "enum": []string{"new_call", "follow_up", "noise"}},
		"underlying":  map[string]any{"type": "string"},
		"strike":      map[string]any{"type": "integer"},
		"option_type": map[string]any{"type": "string", "enum": []string{"CE", "PE", ""}},
		"trigger":     map[string]any{"type": "string"},
		"sl":          map[string]any{"type": "string"},
		"targets":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"action":      map[string]any{"type": "string", "enum": []string{"activate", "exit", "sl_hit", "target_hit", "move_sl", "set_targets", "modify_entry", "safe_book", "cancel", "none"}},
		"new_sl":      map[string]any{"type": "string"},
		"about_call":  map[string]any{"type": "boolean"},
		"confidence":  map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}},
		"timing":      map[string]any{"type": "string", "enum": []string{"today", "tomorrow"}},
		"reason":      map[string]any{"type": "string"},
	},
}

// Reply caps. Providers count max_tokens against the per-minute budget up
// front, so the cap is kept near the reply's size: the JSON reply is
// 80-150 tokens. Reasoning models need room for hidden reasoning at
// effort low.
const (
	llmMaxTokens          = 200
	llmMaxTokensReasoning = 400
	// llmMaxTokensThinking is for a model that cannot stop thinking, and for
	// a reply cut off at the smaller cap: thinking counts as reply tokens.
	llmMaxTokensThinking = 2000
)

// maxTokens is r's reply cap.
func (r *OpenAIReader) maxTokens() int {
	switch e := r.effort(); {
	case e == "" || e == "none":
		return llmMaxTokens
	case e != r.reasoning:
		return llmMaxTokensThinking
	}
	return llmMaxTokensReasoning
}

// effortError is a request refused for its reasoning_effort, or perhaps for
// it: a 400 without a clear reason before the API answered once.
type effortError struct{ error }

func (e effortError) Unwrap() error { return e.error }

// effort is the reasoning_effort to send: the setting, or what the API took
// after it refused the setting.
func (r *OpenAIReader) effort() string {
	if e := r.learnt.Load(); e != nil {
		return *e
	}
	return r.reasoning
}

// easeEffort takes the next reasoning_effort after the API refused e: a model
// that must think refuses "none" and gets "low"; one that knows no such
// setting gets none sent. false = nothing left to try.
func (r *OpenAIReader) easeEffort(e string) bool {
	if e == "" {
		return false
	}
	next := ""
	if e == "none" {
		next = "low"
	}
	r.learnt.Store(&next)
	return true
}

// OpenAIReader reads messages with any OpenAI-compatible chat API (Groq,
// xAI, OpenAI) using a strict JSON schema response.
type OpenAIReader struct {
	baseURL, apiKey, model string
	// reasoning is "reasoning_effort" for reasoning models (gpt-oss:
	// low|medium|high); "" sends none. Low keeps hidden reasoning tokens,
	// and so rate-limit use, small.
	reasoning string
	client    *http.Client
	// noStrict: the API refused the strict json_schema format once
	// (some OpenAI-compatible APIs do not take it); later reads ask for
	// plain JSON with the keys named in the prompt at once.
	noStrict atomic.Bool
	// learnt is the reasoning_effort used since the API refused the setting
	// (easeEffort); nil = the setting works.
	learnt atomic.Pointer[string]
	// answered: the API took a request, so its settings are fine.
	answered atomic.Bool
}

// ModelName is the model this reader asks (the scheduler retries a bad
// reply on another model first).
func (r *OpenAIReader) ModelName() string { return r.model }

// Usage is one request's token count.
type Usage struct {
	Prompt     int `json:"prompt_tokens"`
	Completion int `json:"completion_tokens"`
	Total      int `json:"total_tokens"`
}

// NewOpenAIReader builds a reader for baseURL (e.g.
// https://api.groq.com/openai/v1).
func NewOpenAIReader(baseURL, apiKey, model, reasoning string) *OpenAIReader {
	return &OpenAIReader{
		baseURL:   strings.TrimRight(baseURL, "/"),
		apiKey:    apiKey,
		model:     model,
		reasoning: llmconf.Effort(reasoning),
		client:    &http.Client{Timeout: 15 * time.Second},
	}
}

// CheckModel confirms the configured model is served by the API.
func (r *OpenAIReader) CheckModel(ctx context.Context) error {
	return llmconf.CheckModel(ctx, r.client, r.baseURL, r.apiKey, r.model)
}

// Read asks the model for one message's reading, once. A 429, 5xx or
// network failure comes back as *rateError; the scheduler owns retries. A
// refused thinking setting is changed (easeEffort), at once and for good.
func (r *OpenAIReader) Read(ctx context.Context, text, contextText string) (LLMResult, error) {
	for {
		effort := r.effort()
		res, err := r.read(ctx, text, contextText, effort)
		var refused effortError
		if !errors.As(err, &refused) {
			return res, err
		}
		if !r.easeEffort(effort) {
			r.learnt.Store(nil) // it was not the setting
			return res, refused.error
		}
	}
}

func (r *OpenAIReader) read(ctx context.Context, text, contextText, effort string) (LLMResult, error) {
	user := "Message:\n" + text
	switch {
	case strings.HasPrefix(contextText, ctxHeader):
		user = contextText + "\n\nNew message:\n" + text
	case contextText != "":
		user = "This message is a reply to:\n" + contextText + "\n\n" + user
	}
	if hint := emojiHint(text); hint != "" {
		user += "\n" + hint
	}
	req := map[string]any{
		"model":       r.model,
		"temperature": 0,
		// The JSON reply is ~60 tokens. A cap keeps the request inside
		// per-minute output-token limits, which count max_tokens up front.
		"max_tokens": r.maxTokens(),
		"messages": []map[string]string{
			{"role": "system", "content": systemPromptFor(text, contextText)},
			{"role": "user", "content": user},
		},
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": "telegram_call", "strict": true, "schema": llmSchema},
		},
	}
	if effort != "" {
		req["reasoning_effort"] = effort
	}
	if r.noStrict.Load() {
		req["response_format"] = map[string]any{"type": "json_object"}
		msgs := req["messages"].([]map[string]string)
		msgs[0] = map[string]string{"role": "system", "content": msgs[0]["content"] + "\n\n" + jsonKeysHint(llmSchema)}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return LLMResult{}, err
	}
	res, err := r.postValid(ctx, body)
	switch {
	case errors.Is(err, errTruncated) && req["max_tokens"] != llmMaxTokensThinking:
		// A reply longer than the small cap: once more with room.
		req["max_tokens"] = llmMaxTokensThinking
	case errors.Is(err, errBadGeneration), errors.Is(err, errBadJSON):
		// The reply broke the schema (Groq "json_validate_failed": some
		// models emit garbage under strict json_schema, "{\".Order"), or
		// was not a valid reading. Once more in plain JSON mode, the keys
		// named in the prompt and checked here (valid), with room and a
		// little temperature so the same greedy output is not produced
		// again.
		req["max_tokens"] = max(r.maxTokens(), llmMaxTokensReasoning)
		req["temperature"] = llmRetryTemperature
		req["response_format"] = map[string]any{"type": "json_object"}
		msgs := req["messages"].([]map[string]string)
		msgs[0] = map[string]string{"role": "system", "content": msgs[0]["content"] + "\n\n" + jsonKeysHint(llmSchema)}
	default:
		return res, err
	}
	if body, err = json.Marshal(req); err != nil {
		return LLMResult{}, err
	}
	used := res.Usage
	res, err = r.postValid(ctx, body)
	res.Usage.Prompt += used.Prompt
	res.Usage.Completion += used.Completion
	res.Usage.Total += used.Total
	return res, err
}

// postValid sends one request and checks the reading's enum fields, which
// plain JSON mode does not enforce.
func (r *OpenAIReader) postValid(ctx context.Context, body []byte) (LLMResult, error) {
	res, err := r.post(ctx, body)
	if err == nil {
		res.normalize()
		err = res.valid()
	}
	return res, err
}

// jsonKeysHint names the schema's keys for plain JSON mode.
func jsonKeysHint(schema map[string]any) string {
	keys, _ := schema["required"].([]string)
	return "Reply with one JSON object only, with exactly these keys: " + strings.Join(keys, ", ") + "."
}

var (
	validKinds       = map[string]bool{"new_call": true, "follow_up": true, "noise": true}
	validActions     = map[string]bool{"": true, "activate": true, "exit": true, "sl_hit": true, "target_hit": true, "move_sl": true, "set_targets": true, "modify_entry": true, "safe_book": true, "cancel": true, "none": true}
	validConfidence  = map[string]bool{"": true, "high": true, "medium": true, "low": true}
	validOptionTypes = map[string]bool{"": true, "CE": true, "PE": true}
)

// Synonyms models write for the enum values. Only unambiguous ones: a
// follow-up "buy" could be an activation or a new call, so it stays bad.
var (
	kindSynonyms = map[string]string{
		"call": "new_call", "new": "new_call", "newcall": "new_call", "new call": "new_call", "buy": "new_call", "trade": "new_call",
		"followup": "follow_up", "follow-up": "follow_up", "follow up": "follow_up", "update": "follow_up",
		"none": "noise", "other": "noise", "spam": "noise", "promo": "noise", "promotion": "noise",
	}
	actionSynonyms = map[string]string{
		"active": "activate", "activated": "activate", "activation": "activate",
		"close": "exit", "book": "exit", "book_profit": "exit", "exit_all": "exit", "square_off": "exit",
		"sl": "sl_hit", "stoploss_hit": "sl_hit", "stop_loss_hit": "sl_hit", "stop_hit": "sl_hit",
		"target": "target_hit", "tgt_hit": "target_hit", "targets_hit": "target_hit", "target_achieved": "target_hit",
		"trail_sl": "move_sl", "trail": "move_sl", "modify_sl": "move_sl", "update_sl": "move_sl",
		"targets": "set_targets", "update_targets": "set_targets",
		"cancelled": "cancel", "canceled": "cancel",
		"no_action": "none", "nothing": "none", "null": "none",
	}
	optionTypeSynonyms = map[string]string{"CALL": "CE", "PUT": "PE", "C": "CE", "P": "PE"}
)

// normalize maps the enum spellings models use onto the schema's values
// before valid checks them: lenient reading, strict deciding. A new call's
// action is never read by decide, so any value there is dropped.
func (r *LLMResult) normalize() {
	norm := func(v string) string { return strings.ToLower(strings.TrimSpace(v)) }
	r.Kind = norm(r.Kind)
	if k, ok := kindSynonyms[r.Kind]; ok {
		r.Kind = k
	}
	r.Action = strings.ReplaceAll(norm(r.Action), " ", "_")
	if a, ok := actionSynonyms[r.Action]; ok {
		r.Action = a
	}
	if r.Kind == "new_call" && !validActions[r.Action] {
		r.Action = ""
	}
	r.Confidence = norm(r.Confidence)
	if r.Timing = norm(r.Timing); r.Timing != "tomorrow" {
		r.Timing = "today" // unknown/blank defaults to today
	}
	r.OptionType = strings.ToUpper(strings.TrimSpace(r.OptionType))
	if o, ok := optionTypeSynonyms[r.OptionType]; ok {
		r.OptionType = o
	}
}

// valid checks a reading's enum fields (errBadJSON if one is off).
func (r LLMResult) valid() error {
	switch {
	case !validKinds[r.Kind]:
		return fmt.Errorf("%w: kind %q", errBadJSON, r.Kind)
	case !validActions[r.Action]:
		return fmt.Errorf("%w: action %q", errBadJSON, r.Action)
	case !validConfidence[r.Confidence]:
		return fmt.Errorf("%w: confidence %q", errBadJSON, r.Confidence)
	case !validOptionTypes[strings.ToUpper(r.OptionType)]:
		return fmt.Errorf("%w: option_type %q", errBadJSON, r.OptionType)
	}
	return nil
}

// llmRetryTemperature is the temperature of the retry after a rejected
// generation.
const llmRetryTemperature = 0.3

// errTruncated is a reply cut off at max_tokens.
var errTruncated = errors.New("reply cut off at max_tokens")

// errBadGeneration is a 400 the provider sends when the model's reply
// did not validate against the JSON schema (Groq "json_validate_failed").
var errBadGeneration = errors.New("model reply failed the JSON schema")

// errBadJSON is a 200 reply whose content is not the schema's JSON.
var errBadJSON = errors.New("bad JSON from model")

// isBadReply reports a reply that failed on this message (rejected by
// the schema, cut off, or not JSON), as opposed to an outage: another
// provider may read the same message.
func isBadReply(err error) bool {
	return errors.Is(err, errBadGeneration) || errors.Is(err, errTruncated) || errors.Is(err, errBadJSON)
}

// strictRefused reports a 400 that refuses the json_schema response
// format itself (not a reply that failed it).
func strictRefused(body []byte) bool {
	b := bytes.ToLower(body)
	return bytes.Contains(b, []byte("response_format")) || bytes.Contains(b, []byte("json_schema")) ||
		bytes.Contains(b, []byte("response_schema"))
}

// refusedFor is how long a company that refuses the key, the credit or the
// model is not asked again.
const refusedFor = 10 * time.Minute

// post sends one request.
func (r *OpenAIReader) post(ctx context.Context, body []byte) (LLMResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return LLMResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return LLMResult{}, &rateError{wait: 2 * time.Second, err: err}
	}
	defer resp.Body.Close()
	rate := readRate(resp.Header, strings.HasSuffix(req.URL.Hostname(), "groq.com"))
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		b = []byte(llmconf.Redact(string(b), r.apiKey))
		err := fmt.Errorf("HTTP %d: %s", resp.StatusCode, b[:min(len(b), 600)])
		if resp.StatusCode == http.StatusBadRequest &&
			(bytes.Contains(b, []byte("json_validate_failed")) || bytes.Contains(b, []byte("does not match the expected schema"))) {
			return LLMResult{}, fmt.Errorf("%w: %v", errBadGeneration, err)
		}
		if (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) &&
			(bytes.Contains(bytes.ToLower(b), []byte("reasoning")) || bytes.Contains(bytes.ToLower(b), []byte("thinking"))) {
			return LLMResult{}, effortError{err}
		}
		if resp.StatusCode == http.StatusBadRequest && strictRefused(b) {
			// The API does not take the strict schema: the read is
			// retried in plain JSON mode, and later reads skip it.
			r.noStrict.Store(true)
			return LLMResult{}, fmt.Errorf("%w: strict schema refused: %v", errBadGeneration, err)
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			re := &rateError{wait: retryAfter(resp.Header.Get("Retry-After")), rate: rate, err: err}
			if resp.StatusCode == http.StatusTooManyRequests {
				re.limited, re.stated = true, statedWait(resp.Header.Get("Retry-After"), string(b), time.Now())
				re.dayLimit, re.dayUsed, re.dayWait = parseDayLimit(string(b))
				if limit, used, wait := parseDayRequests(string(b)); limit > 0 {
					re.rate.dayReqLimit, re.rate.dayReqLeft, re.dayWait = limit, max(limit-used, 0), wait
				}
			}
			return LLMResult{}, re
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound:
			// The account, not the message: another company reads it, and
			// this one is left alone for a while.
			return LLMResult{}, &rateError{wait: refusedFor, refused: llmconf.StatusText(resp.StatusCode), err: err}
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			if !r.answered.Load() {
				return LLMResult{}, effortError{err}
			}
		}
		return LLMResult{}, err
	}
	r.answered.Store(true)
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage Usage `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return LLMResult{}, err
	}
	if len(out.Choices) == 0 {
		return LLMResult{Usage: out.Usage}, fmt.Errorf("%w: no choices", errBadJSON)
	}
	var res LLMResult
	content := out.Choices[0].Message.Content
	if json.Unmarshal([]byte(content), &res) != nil {
		res = LLMResult{}
		content = extractJSON(content) // a code fence or prose around it
	}
	if err := json.Unmarshal([]byte(content), &res); err != nil {
		if out.Choices[0].FinishReason == "length" {
			return LLMResult{Usage: out.Usage}, fmt.Errorf("%w: %v", errTruncated, err)
		}
		return LLMResult{Usage: out.Usage}, fmt.Errorf("%w (%s): %v", errBadJSON, out.Choices[0].FinishReason, err)
	}
	res.Usage, res.rate = out.Usage, rate
	return res, nil
}

// reDayLimit reads Groq's tokens-per-day 429: "on tokens per day (TPD):
// Limit 200000, Used 199127, Requested 1215. Please try again in 2m27.744s."
var reDayLimit = regexp.MustCompile(`per day \(TPD\): Limit (\d+), Used (\d+)(?:.*?try again in ([0-9hms.]+))?`)

// parseDayLimit returns a tokens-per-day 429's limit, count and wait;
// limit 0 when the body is not one. The wait is at least a minute and at
// most an hour, so a misread never blocks a key for the day.
func parseDayLimit(body string) (limit, used int, wait time.Duration) {
	return parsePerDay(reDayLimit, body)
}

// reDayRequests reads Groq's requests-per-day 429: "on requests per day
// (RPD): Limit 100, Used 100, Requested 1. Please try again in 14m24s."
var reDayRequests = regexp.MustCompile(`per day \(RPD\): Limit (\d+), Used (\d+)(?:.*?try again in ([0-9hms.]+))?`)

// parseDayRequests is parseDayLimit for a requests-per-day 429.
func parseDayRequests(body string) (limit, used int, wait time.Duration) {
	return parsePerDay(reDayRequests, body)
}

func parsePerDay(re *regexp.Regexp, body string) (limit, used int, wait time.Duration) {
	m := re.FindStringSubmatch(body)
	if m == nil {
		return 0, 0, 0
	}
	limit, _ = strconv.Atoi(m[1])
	used, _ = strconv.Atoi(m[2])
	wait, _ = time.ParseDuration(strings.TrimSuffix(m[3], "."))
	return limit, used, min(max(wait, time.Minute), time.Hour)
}

// reRetryDelay is Gemini's wait in a 429 body; reTryAgain the wait in words
// ("Please try again in 14m24s", "Please retry in 34.07s", "in 20 seconds").
var (
	reRetryDelay = regexp.MustCompile(`"retryDelay":\s*"(\d+(?:\.\d+)?s)"`)
	reTryAgain   = regexp.MustCompile(`(?i)\b(?:try again|retry) (?:in|after) ((?:\d+(?:\.\d+)? ?(?:milli|ms|[hms]))+)`)
)

// statedWait is how long a 429 says to wait, in its Retry-After header
// (seconds or a date) or its body, the longest of them: 1s to 24h, 0 when it
// does not say.
func statedWait(header, body string, now time.Time) time.Duration {
	var wait time.Duration
	header = strings.TrimSpace(header)
	if secs, err := strconv.ParseFloat(header, 64); err == nil && secs >= 0 {
		wait = max(time.Duration(min(secs, 24*60*60)*float64(time.Second)), time.Second)
	} else if t, err := http.ParseTime(header); err == nil {
		wait = max(t.Sub(now), time.Second)
	}
	for _, re := range []*regexp.Regexp{reRetryDelay, reTryAgain} {
		if m := re.FindStringSubmatch(body); m != nil {
			if d, err := time.ParseDuration(strings.ToLower(strings.ReplaceAll(m[1], " ", ""))); err == nil {
				wait = max(wait, d, time.Second)
			}
		}
	}
	return min(wait, 24*time.Hour)
}

// retryAfter is the short wait after an outage (5xx), from the Retry-After
// seconds: 1s to 20s, 3s if absent.
func retryAfter(v string) time.Duration {
	secs, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || secs <= 0 {
		return 3 * time.Second
	}
	d := time.Duration(secs*1000) * time.Millisecond
	return min(max(d, time.Second), 20*time.Second)
}

// llmKeywords mark a message worth an LLM call.
// Bare "pe"/"ce" are left out: "pe" is Hindi for "on" ("youtube pe").
var llmKeywords = regexp.MustCompile(`(?i)\b(buy|sell|nifty|banknifty|sensex|target|tgt|sl|stop|stoploss|exit|book|cost|ctc|trail|trailing|cancel|avoid|hit|done|close|square)\b|\b\d{4,6}\s*(ce|pe)\b|\b(ce|pe)\s*\d{4,6}\b`)

// needsLLM skips messages that cannot be an instruction: price ticks like
// "193🔥🔥" and chat with no trade words ("Ajao bhai log"). A reply to a
// call always goes, whatever its words ("jaldi niklo" = exit now). It keeps
// LLM calls within free-tier rate limits.
func needsLLM(text string, replyToCall bool) bool {
	letters := 0
	for _, r := range text {
		if unicode.IsLetter(r) {
			letters++
		}
	}
	if letters < 3 {
		return false
	}
	return replyToCall || llmKeywords.MatchString(text) || lexWorthLLM(text)
}

// hostOf is the host of an API base URL, for display.
func hostOf(baseURL string) string {
	if u, err := url.Parse(baseURL); err == nil && u.Host != "" {
		return u.Host
	}
	return baseURL
}

// extractJSON cuts the first {...} object out of s (models sometimes wrap
// it in prose or a code fence).
func extractJSON(s string) string {
	i, j := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}')
	if i < 0 || j < i {
		return s
	}
	return s[i : j+1]
}
