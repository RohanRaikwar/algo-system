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
	// Fast: read by the fast trade-context model (small schema).
	Fast bool `json:"fast,omitempty"`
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
}

// rateError is a request the provider refused for now (429, 5xx, network):
// the scheduler tries again, on another provider or after wait.
type rateError struct {
	wait time.Duration
	rate rateInfo
	err  error
	// A tokens-per-day 429 (Groq "TPD"): the provider's daily limit, its
	// count, and its wait. dayLimit 0 = not a daily limit.
	dayLimit, dayUsed int
	dayWait           time.Duration
}

func (e *rateError) Error() string { return e.err.Error() }
func (e *rateError) Unwrap() error { return e.err }

// readRate reads Groq/OpenAI rate-limit headers.
func readRate(h http.Header) rateInfo {
	n, err := strconv.Atoi(h.Get("x-ratelimit-remaining-tokens"))
	if err != nil {
		return rateInfo{}
	}
	r := rateInfo{ok: true, remainingTokens: n}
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

	promptNoise = `kind noise: messages with no call or follow-up: price ticks "193🔥"/"55 ✅", result recaps "280 To 400"/"70 ➜ 150 Target HIT", a lone "wait for entry", "not active yet", "First target done", "Abi ctc h", partial booking "Kuchh profit book kar lena", optional advice "Safe trader exit kar sakte h"/"Only risky traders", sizing "Buy 1/2 lots only", commentary "Trade reverse from support", promotions, gold/forex.`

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

// llmFastCtxPrompt is the fast model's prompt: a message in a trade
// context only, no "english" field, a small schema (llmCtxSchema).
var llmFastCtxPrompt = joinPrompt(
	`Read one new message from an Indian options Telegram group (Hinglish) about an open option call, and answer as JSON.`,
	promptFollowUp,
	promptContext,
	`kind: follow_up with its action when the message tells traders to act on the call; new_call when it posts a different contract with its own entry (fill nothing else); noise for anything else (price ticks, "wait for entry", "not active yet", recaps, partial booking, promotions), action "none".
new_sl: the new stop for move_sl, else "". targets: the target premiums for set_targets, else []. confidence "high" only if the meaning is clear; "low" when unsure. reason: few words.`)

// llmCtxSchema is the fast model's reply: a subset of LLMResult.
var llmCtxSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"kind", "action", "new_sl", "targets", "about_call", "confidence", "reason"},
	"properties": map[string]any{
		"kind":       map[string]any{"type": "string", "enum": []string{"new_call", "follow_up", "noise"}},
		"action":     map[string]any{"type": "string", "enum": []string{"activate", "exit", "sl_hit", "target_hit", "move_sl", "set_targets", "modify_entry", "cancel", "none"}},
		"new_sl":     map[string]any{"type": "string"},
		"targets":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"about_call": map[string]any{"type": "boolean"},
		"confidence": map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}},
		"reason":     map[string]any{"type": "string"},
	},
}

// fastCtx reports whether r reads this request with the small context
// prompt.
func (r *OpenAIReader) fastCtx(contextText string) bool {
	return r.ctxOnly && strings.HasPrefix(contextText, ctxHeader)
}

// estimateFastCtx is a fast-context request's token cost before it is
// sent (see estimate).
func estimateFastCtx(text, ctxText string) int {
	return (len(llmFastCtxPrompt)+len(text)+len(ctxText))/4 + llmMaxTokensCtx
}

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
		"action":      map[string]any{"type": "string", "enum": []string{"activate", "exit", "sl_hit", "target_hit", "move_sl", "set_targets", "modify_entry", "cancel", "none"}},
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
	llmMaxTokensCtx       = 100 // the fast context reply: ~40 tokens
)

// maxTokens is r's reply cap.
func (r *OpenAIReader) maxTokens(fast bool) int {
	switch {
	case r.reasoning != "" && r.reasoning != "none":
		return llmMaxTokensReasoning
	case fast:
		return llmMaxTokensCtx
	}
	return llmMaxTokens
}

// OpenAIReader reads messages with any OpenAI-compatible chat API (Groq,
// xAI, OpenAI) using a strict JSON schema response.
type OpenAIReader struct {
	baseURL, apiKey, model string
	// reasoning is "reasoning_effort" for reasoning models (gpt-oss:
	// low|medium|high); "" sends none. Low keeps hidden reasoning tokens,
	// and so rate-limit use, small.
	reasoning string
	// ctxOnly: a reader of trade-context messages only, with the small
	// prompt and schema (the fast model). Other messages get the full one.
	ctxOnly bool
	client  *http.Client
	// noStrict: the API refused the strict json_schema format once
	// (some OpenAI-compatible APIs do not take it); later reads ask for
	// plain JSON with the keys named in the prompt at once.
	noStrict atomic.Bool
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
	if reasoning == "" && thinksByDefault(model) {
		reasoning = "none"
	}
	return &OpenAIReader{
		baseURL:   strings.TrimRight(baseURL, "/"),
		apiKey:    apiKey,
		model:     model,
		reasoning: reasoning,
		client:    &http.Client{Timeout: 15 * time.Second},
	}
}

// thinksByDefault reports a model that reasons before answering unless
// told not to (Qwen3 on Groq). Its hidden thinking eats the small reply
// cap and the provider rejects the cut JSON ("json_validate_failed",
// failed_generation "{"), so such a model gets reasoning_effort "none"
// when TG_LLM_REASONING is unset.
func thinksByDefault(model string) bool {
	return strings.Contains(strings.ToLower(model), "qwen3")
}

// NewFastContextReader builds the fast trade-context reader.
func NewFastContextReader(baseURL, apiKey, model, reasoning string) *OpenAIReader {
	r := NewOpenAIReader(baseURL, apiKey, model, reasoning)
	r.ctxOnly = true
	return r
}

// CheckModel confirms the configured model is served by the API.
func (r *OpenAIReader) CheckModel(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.baseURL+"/models", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("models: HTTP %d: %s", resp.StatusCode, b)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return err
	}
	var ids []string
	for _, m := range list.Data {
		// Gemini's OpenAI API lists "models/gemini-…".
		if m.ID == r.model || strings.TrimPrefix(m.ID, "models/") == r.model {
			return nil
		}
		ids = append(ids, m.ID)
	}
	return fmt.Errorf("model %q not served; available: %s", r.model, strings.Join(ids, ", "))
}

// Read asks the model for one message's reading, once. A 429, 5xx or
// network failure comes back as *rateError; the scheduler owns retries.
func (r *OpenAIReader) Read(ctx context.Context, text, contextText string) (LLMResult, error) {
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
	fast := r.fastCtx(contextText)
	system, schema, name := systemPromptFor(text, contextText), llmSchema, "telegram_call"
	if fast {
		system, schema, name = llmFastCtxPrompt, llmCtxSchema, "telegram_context"
	}
	req := map[string]any{
		"model":       r.model,
		"temperature": 0,
		// The JSON reply is ~60 tokens. A cap keeps the request inside
		// per-minute output-token limits, which count max_tokens up front.
		"max_tokens": r.maxTokens(fast),
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": name, "strict": true, "schema": schema},
		},
	}
	if r.reasoning != "" {
		req["reasoning_effort"] = r.reasoning
	}
	if r.noStrict.Load() {
		req["response_format"] = map[string]any{"type": "json_object"}
		msgs := req["messages"].([]map[string]string)
		msgs[0] = map[string]string{"role": "system", "content": msgs[0]["content"] + "\n\n" + jsonKeysHint(schema)}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return LLMResult{}, err
	}
	res, err := r.postValid(ctx, body, fast)
	switch {
	case errors.Is(err, errTruncated) && req["max_tokens"] != llmMaxTokensReasoning:
		// A reply longer than the small cap: once more with room.
		req["max_tokens"] = llmMaxTokensReasoning
	case errors.Is(err, errBadGeneration), errors.Is(err, errBadJSON):
		// The reply broke the schema (Groq "json_validate_failed": some
		// models emit garbage under strict json_schema, "{\".Order"), or
		// was not a valid reading. Once more in plain JSON mode, the keys
		// named in the prompt and checked here (valid), with room and a
		// little temperature so the same greedy output is not produced
		// again.
		req["max_tokens"] = llmMaxTokensReasoning
		req["temperature"] = llmRetryTemperature
		req["response_format"] = map[string]any{"type": "json_object"}
		msgs := req["messages"].([]map[string]string)
		msgs[0] = map[string]string{"role": "system", "content": msgs[0]["content"] + "\n\n" + jsonKeysHint(schema)}
	default:
		if fast && err == nil {
			res = normalizeFast(res)
		}
		return res, err
	}
	if body, err = json.Marshal(req); err != nil {
		return LLMResult{}, err
	}
	res, err = r.postValid(ctx, body, fast)
	if fast && err == nil {
		res = normalizeFast(res)
	}
	return res, err
}

// postValid sends one request and checks the reading's enum fields, which
// plain JSON mode does not enforce.
func (r *OpenAIReader) postValid(ctx context.Context, body []byte, fast bool) (LLMResult, error) {
	res, err := r.post(ctx, body)
	if err == nil {
		res.normalize()
		err = res.valid(fast)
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
	validActions     = map[string]bool{"": true, "activate": true, "exit": true, "sl_hit": true, "target_hit": true, "move_sl": true, "set_targets": true, "modify_entry": true, "cancel": true, "none": true}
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
func (r LLMResult) valid(fast bool) error {
	switch {
	case !validKinds[r.Kind]:
		return fmt.Errorf("%w: kind %q", errBadJSON, r.Kind)
	case !validActions[r.Action]:
		return fmt.Errorf("%w: action %q", errBadJSON, r.Action)
	case !validConfidence[r.Confidence]:
		return fmt.Errorf("%w: confidence %q", errBadJSON, r.Confidence)
	case !fast && !validOptionTypes[strings.ToUpper(r.OptionType)]:
		return fmt.Errorf("%w: option_type %q", errBadJSON, r.OptionType)
	}
	return nil
}

// normalizeFast completes a fast context reply as a full LLMResult: a
// follow-up with no action is noise; Fast marks it for escalation checks.
func normalizeFast(res LLMResult) LLMResult {
	if res.Kind == "follow_up" && (res.Action == "" || res.Action == "none") {
		res.Kind = "noise"
	}
	if res.Action == "" {
		res.Action = "none"
	}
	res.Fast = true
	return res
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
	rate := readRate(resp.Header)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 600))
		err := fmt.Errorf("HTTP %d: %s", resp.StatusCode, b)
		if resp.StatusCode == http.StatusBadRequest &&
			(bytes.Contains(b, []byte("json_validate_failed")) || bytes.Contains(b, []byte("does not match the expected schema"))) {
			return LLMResult{}, fmt.Errorf("%w: %v", errBadGeneration, err)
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
				re.dayLimit, re.dayUsed, re.dayWait = parseDayLimit(string(b))
			}
			return LLMResult{}, re
		}
		return LLMResult{}, err
	}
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
		return LLMResult{}, fmt.Errorf("%w: no choices", errBadJSON)
	}
	var res LLMResult
	content := out.Choices[0].Message.Content
	if json.Unmarshal([]byte(content), &res) != nil {
		res = LLMResult{}
		content = extractJSON(content) // a code fence or prose around it
	}
	if err := json.Unmarshal([]byte(content), &res); err != nil {
		if out.Choices[0].FinishReason == "length" {
			return LLMResult{}, fmt.Errorf("%w: %v", errTruncated, err)
		}
		return LLMResult{}, fmt.Errorf("%w (%s): %v", errBadJSON, out.Choices[0].FinishReason, err)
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
	m := reDayLimit.FindStringSubmatch(body)
	if m == nil {
		return 0, 0, 0
	}
	limit, _ = strconv.Atoi(m[1])
	used, _ = strconv.Atoi(m[2])
	wait, _ = time.ParseDuration(strings.TrimSuffix(m[3], "."))
	return limit, used, min(max(wait, time.Minute), time.Hour)
}

// retryAfter parses a Retry-After seconds value: 1s to 20s, 3s if absent.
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
