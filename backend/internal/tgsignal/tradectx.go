package tgsignal

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/tgcall"
)

// A trade context is one published call and every later message about it:
// the caller's price posts ("➡️280🔥🔥🔥"), "Active", stop moves, exits,
// and what stratengine did with the call. A message linked to a context is
// read with the whole context, so "Abi active nhi hua h wait karna" is not
// taken for a confirmation. The calls wait for the caller's confirmation
// (STRAT_TG_WAIT_ACTIVE); the context sends it.

// ctxMsg is one message in a context and what was made of it.
type ctxMsg struct {
	MsgID int
	At    time.Time
	Text  string
	Read  string // "price 280", "activate", "none", ...
}

// tradeCtx is one call's context.
type tradeCtx struct {
	call    model.TGSignal
	msgs    []ctxMsg
	prices  []int64      // the caller's price posts (paise)
	msgIDs  map[int]bool // the call and every message linked to it
	active  bool         // stratengine reported ACTIVE
	held    bool         // stratengine reported ENTERED
	filled  bool         // stratengine reported FILLED: we own the position
	closed  bool         // EXIT, DROPPED, REFUSED or ENTRY_REFUSED
	closeAt time.Time
	// armedAt is the time of the last ARMED/REPLACED event: a close
	// event from before it (published out of order) is stale.
	armedAt time.Time
	// heldAt is the time of the last ENTERED/FILLED event.
	heldAt time.Time
	// armUntil is the end of the arm window stratengine gave the call
	// (ARMED "waits 90m"); zero when unknown. A call not bought by then is
	// no longer open for attribution, even when its DROPPED never came.
	armUntil time.Time
	// confirmSent: an activate was published and not refused; later price
	// posts do not send another.
	confirmSent bool
	// rebuy: the call was already bought and sold, and is armed again. Only
	// the caller's clear Active (a local read) buys it again.
	rebuy bool
	// superseded: closed by a newer call on its contract; the caller's
	// Active or price in its thread brings it back (reactivable).
	superseded bool
	state      string // last stratengine event, "" before the first
	// verified: the LLM agreed with the call (or the call was read by the
	// LLM, or the regex alone with no LLM). Until then a confirmation is
	// held in queued, not sent. version counts edits of the call.
	verified bool
	version  int
	queued   []inMsg
	// sm is the call in the shared state machine, compared only
	// (stateshadow.go); smDiff is the difference last reported.
	sm     tgcall.State
	smDiff string
	// w orders the call's messages; only its mailbox touches it.
	w *ctxWorker
}

// ctxWorker runs one call's messages in order. LLM readings come back in
// any order and are applied in the order their messages came (ready,
// applySeq).
type ctxWorker struct {
	box      mailbox
	nextSeq  uint64
	applySeq uint64
	ready    map[uint64]func()
}

func newCtxWorker() *ctxWorker { return &ctxWorker{ready: make(map[uint64]func())} }

// apply runs f as reading seq once every earlier reading ran. Call it
// from the worker's mailbox.
func (w *ctxWorker) apply(seq uint64, f func()) {
	w.ready[seq] = f
	for {
		g, ok := w.ready[w.applySeq]
		if !ok {
			return
		}
		delete(w.ready, w.applySeq)
		w.applySeq++
		g()
	}
}

// ctxMsgsKept is how many messages the prompt shows.
const ctxMsgsKept = 10

// closedCtxKept is how long a closed context still links late replies.
const closedCtxKept = time.Hour

// contexts holds the open (and recently closed) contexts of every chat.
type contexts struct {
	mu     sync.Mutex
	byChat map[int64][]*tradeCtx
	// onDiff, when set, gets each disagreement with the shared state
	// machine. It runs under mu and must not block.
	onDiff func(model.TGStateDiff)
}

func newContexts() *contexts { return &contexts{byChat: make(map[int64][]*tradeCtx)} }

// open starts the context of a published call; verified as for
// tradeCtx.verified. An edit of the call updates its levels and, unless
// the call is held, needs its own check.
func (cs *contexts) open(c model.TGSignal, verified bool, now time.Time) (*tradeCtx, int) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.prune(c.ChatID, now)
	for _, tc := range cs.byChat[c.ChatID] {
		if tc.call.MsgID == c.MsgID {
			tc.call = c
			tc.version++
			if !tc.held {
				tc.verified = verified
			}
			return tc, tc.version
		}
	}
	tc := &tradeCtx{call: c, msgIDs: map[int]bool{c.MsgID: true}, verified: verified, w: newCtxWorker()}
	cs.byChat[c.ChatID] = append(cs.byChat[c.ChatID], tc)
	return tc, 0
}

// setEntry moves a waiting call's entry (the caller's "Entry modify"):
// the stop moves by the same amount, as stratengine does. False when the
// call is held or closed: its levels stay.
func (cs *contexts) setEntry(tc *tradeCtx, entry int64) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if tc.held || tc.closed || entry <= 0 {
		return false
	}
	shift := entry - tc.call.TriggerPaise
	tc.call.TriggerPaise = entry
	tc.call.SLPaise = max(tc.call.SLPaise+shift, 5)
	return true
}

// hasOpen reports whether chat has a call that is not closed: armed,
// waiting for its confirmation within its arm window, or held.
func (cs *contexts) hasOpen(chat int64) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	now := time.Now()
	for _, tc := range cs.byChat[chat] {
		if !tc.closed && !tc.lapsed(now) {
			return true
		}
	}
	return false
}

// isVerified reports tc.verified.
func (cs *contexts) isVerified(tc *tradeCtx) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return tc.verified
}

// isHeld reports whether tc's call is bought and not closed.
func (cs *contexts) isHeld(tc *tradeCtx) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return tc.held && !tc.closed
}

// hold keeps a confirmation until the call is verified.
func (cs *contexts) hold(tc *tradeCtx, m inMsg) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	tc.queued = append(tc.queued, m)
}

// verify marks version ver of the call checked and returns the held
// confirmations to send. A stale version changes nothing.
func (cs *contexts) verify(tc *tradeCtx, ver int) ([]inMsg, bool) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if ver != tc.version {
		return nil, false
	}
	// Checked even while closed: an edit can re-arm the call (ARMED)
	// after its check finished.
	tc.verified = true
	if tc.closed {
		return nil, false
	}
	q := tc.queued
	tc.queued = nil
	return q, true
}

// cancel closes tc after the LLM refused its call and drops its held
// confirmations. It reports false for a stale version, a closed call, or
// a call whose confirmation already went out (active or held): stratengine
// may be buying it, and a cancel of a held call sells it.
func (cs *contexts) cancel(tc *tradeCtx, ver int, now time.Time) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	sent := tc.confirmSent && len(tc.queued) == 0
	if ver != tc.version || tc.held || tc.active || tc.closed || sent {
		return false
	}
	tc.closed, tc.closeAt, tc.queued, tc.state = true, now, nil, "CANCELLED"
	return true
}

// isConfirmed reports whether tc's call was confirmed and the confirmation
// sent (not held for the LLM check), or bought.
func (cs *contexts) isConfirmed(tc *tradeCtx) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return (tc.confirmSent && len(tc.queued) == 0) || tc.active || tc.held
}

// prune forgets contexts closed more than closedCtxKept ago. The caller
// holds cs.mu.
func (cs *contexts) prune(chat int64, now time.Time) {
	kept := cs.byChat[chat][:0]
	for _, tc := range cs.byChat[chat] {
		if tc.closed && now.Sub(tc.closeAt) > closedCtxKept && !tc.reactivable(now) {
			continue
		}
		kept = append(kept, tc)
	}
	cs.byChat[chat] = kept
}

// ctxLink is how a message is linked to a context.
type ctxLink int

const (
	linkNone   ctxLink = iota
	linkReply          // replies to the call or a message linked to it
	linkLatest         // no reply: the chat's only open call
	// linkScored: no reply, several open calls, and the post itself picks
	// one: it names its contract, it is "Active" and only one call waits
	// for it, or its price fits only (or clearly best) one call.
	linkScored
	// linkGuess: no reply, several open calls and nothing in the post
	// picks one: the latest posted call is a guess. A guess never acts
	// on a local read; the LLM, shown the other open calls, must say the
	// post is about this call.
	linkGuess
)

// unreplied reports whether l links a post that replies to nothing.
func (l ctxLink) unreplied() bool { return l == linkLatest || l == linkScored || l == linkGuess }

// link finds m's context: by reply chain, else, for a message that
// replies to nothing, the chat's latest open call (highest message id: a
// caller's unreplied post is about the call they posted last). A reply to
// an unknown message is not linked.
func (cs *contexts) link(m inMsg, now time.Time) (*tradeCtx, ctxLink) {
	tc, l, _, _ := cs.linkFull(m, now)
	return tc, l
}

// linkWhy is link and, for linkScored and linkGuess, why that call.
func (cs *contexts) linkWhy(m inMsg, now time.Time) (*tradeCtx, ctxLink, string) {
	tc, l, why, _ := cs.linkFull(m, now)
	return tc, l, why
}

// linkLabel is how a post was linked, for the journal: "reply",
// "latest", "scored: only call waiting for Active (of 2 open: 1, 4)",
// "guess: posted last (of 2 open: 1, 4)"; "" when not linked.
func (cs *contexts) linkLabel(m inMsg, now time.Time) (*tradeCtx, ctxLink, string) {
	tc, l, why, open := cs.linkFull(m, now)
	ids := make([]string, len(open))
	for i, id := range open {
		ids[i] = strconv.Itoa(id)
	}
	of := fmt.Sprintf(" (of %d open: %s)", len(open), strings.Join(ids, ", "))
	switch l {
	case linkReply:
		return tc, l, "reply"
	case linkLatest:
		return tc, l, "latest"
	case linkScored:
		return tc, l, "scored: " + why + of
	case linkGuess:
		return tc, l, "guess: " + why + of
	}
	return tc, l, ""
}

// linkFull is link, why, and the open calls' message ids (oldest first)
// when the post replies to nothing.
func (cs *contexts) linkFull(m inMsg, now time.Time) (*tradeCtx, ctxLink, string, []int) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.prune(m.ChatID, now)
	list := cs.byChat[m.ChatID]
	if m.ReplyTo != 0 {
		for _, tc := range list {
			if tc.msgIDs[m.ReplyTo] {
				return tc, linkReply, "", nil
			}
		}
		return nil, linkNone, "", nil
	}
	var open []*tradeCtx
	var ids []int
	for _, tc := range list {
		if !tc.closed && !tc.lapsed(now) {
			open = append(open, tc)
			ids = append(ids, tc.call.MsgID)
		}
	}
	sort.Ints(ids)
	switch len(open) {
	case 0:
		return nil, linkNone, "", nil
	case 1:
		return open[0], linkLatest, "", ids
	}
	if tc, why := pickOpen(open, m.Text); tc != nil {
		return tc, linkScored, why, ids
	}
	return latestOf(open), linkGuess, "posted last", ids
}

// pickOpen is the one of several open calls an unreplied post is about,
// nil when the post does not tell them apart. Each rule narrows the
// candidates; a rule that matches none is skipped. The caller holds cs.mu.
//  1. The post names a contract: strike (and CE/PE, if given) of a call.
//  2. "Active": the calls still waiting for the caller's confirmation.
//  3. A price (bare post or "Active 215"): the latest call when its
//     premiums fit it (callPrice), else the only other call they fit.
func pickOpen(open []*tradeCtx, text string) (*tradeCtx, string) {
	narrow := func(keep func(*tradeCtx) bool) {
		var c []*tradeCtx
		for _, tc := range open {
			if keep(tc) {
				c = append(c, tc)
			}
		}
		if len(c) > 0 {
			open = c
		}
	}
	if strikes, opt := namedContract(text); len(strikes) > 0 {
		narrow(func(tc *tradeCtx) bool {
			return strikes[tc.call.Strike] && (opt == "" || opt == tc.call.OptionType)
		})
	}
	if len(open) == 1 {
		return open[0], "names its contract"
	}
	if saysActive(text) {
		narrow(func(tc *tradeCtx) bool { return !tc.held && !tc.active && !tc.confirmSent })
		if len(open) == 1 {
			return open[0], "only call waiting for Active"
		}
	}
	price := postedPrice(text)
	if price <= 0 {
		return nil, ""
	}
	// Callers post a running price tape for the call they just posted:
	// the latest call wins whenever the price fits it (Dec 8 #247950
	// "Buy above 160", then "161" … "168", with #247867 "Buy above 165"
	// still open). Only a price the latest cannot be goes to the one
	// other call it fits.
	if latest := latestOf(open); callPrice(latest, price) {
		return latest, "price fits the latest call"
	}
	var fit []*tradeCtx
	for _, tc := range open {
		if callPrice(tc, price) {
			fit = append(fit, tc)
		}
	}
	if len(fit) == 1 {
		return fit[0], "price fits only its premiums"
	}
	return nil, ""
}

// latestOf is the call posted last (highest message id).
func latestOf(open []*tradeCtx) *tradeCtx {
	latest := open[0]
	for _, tc := range open[1:] {
		if tc.call.MsgID > latest.call.MsgID {
			latest = tc
		}
	}
	return latest
}

var (
	reStrikeNum = regexp.MustCompile(`\b(\d{4,6})\b`)
	reOptWord   = regexp.MustCompile(`(?i)\b(ce|pe|call|put)\b`)
	reNum       = regexp.MustCompile(`\d+(?:\.\d+)?`)
)

// namedContract is the strikes a post names (any 4–6 digit number; only
// one equal to an open call's strike counts) and its option type ("CE",
// "PE" or "").
func namedContract(text string) (map[int64]bool, string) {
	var strikes map[int64]bool
	for _, s := range reStrikeNum.FindAllString(text, -1) {
		var v int64
		fmt.Sscan(s, &v)
		if strikes == nil {
			strikes = make(map[int64]bool)
		}
		strikes[v] = true
	}
	opt := ""
	if w := reOptWord.FindString(text); w != "" {
		switch strings.ToLower(w) {
		case "ce", "call":
			opt = "CE"
		default:
			opt = "PE"
		}
	}
	return strikes, opt
}

// postedPrice is the premium (paise) of a bare price post, an "Active
// 215" or an "Exit 28-29" (the first price), 0 if text is none.
func postedPrice(text string) int64 {
	if p := pricePost(text); p > 0 {
		return p
	}
	if reActivePrice.MatchString(text) {
		if n := reNum.FindString(text); n != "" {
			return toPaise(n)
		}
	}
	if p := lexActivePrice(text); p > 0 {
		return p
	}
	return lexExitPrice(text)
}

// reBuyAt is "Buy at 121", "buy @ 115", "entry above 120": a confirmation
// that names the caller's price. The preposition is required, so "Buy
// SENSEX 83300 CE" names none.
var reBuyAt = regexp.MustCompile(`(?i)\b(?:buy|bought|entry|entered)\s*(?:now\s*)?(?:at|@|above|near|on)\s*₹?\s*(\d+(?:\.\d+)?)`)

// confirmPrice is the premium (paise) a confirming post names, 0 if none.
func confirmPrice(text string) int64 {
	if p := postedPrice(text); p > 0 {
		return p
	}
	if m := reBuyAt.FindStringSubmatch(text); m != nil {
		return toPaise(m[1])
	}
	return 0
}

// add records a message in tc.
func (cs *contexts) add(tc *tradeCtx, m inMsg, read string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	tc.msgIDs[m.MsgID] = true
	tc.msgs = append(tc.msgs, ctxMsg{MsgID: m.MsgID, At: m.Sent, Text: m.Text, Read: read})
}

// lastReadOf is how message id was last read in tc ("" if never).
func (cs *contexts) lastReadOf(tc *tradeCtx, id int) string {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for i := len(tc.msgs) - 1; i >= 0; i-- {
		if tc.msgs[i].MsgID == id {
			return tc.msgs[i].Read
		}
	}
	return ""
}

// byCall is the context of the call posted as message id in chat.
func (cs *contexts) byCall(chat int64, id int) *tradeCtx {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for _, tc := range cs.byChat[chat] {
		if tc.call.MsgID == id {
			return tc
		}
	}
	return nil
}

// waits reports whether message id is a call still waiting for its entry.
func (cs *contexts) waits(chat int64, id int, now time.Time) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for _, tc := range cs.byChat[chat] {
		if tc.call.MsgID == id {
			return !tc.closed && !tc.held && !tc.lapsed(now)
		}
	}
	return false
}

// isFilled reports whether stratengine reported tc's entry filled.
func (cs *contexts) isFilled(tc *tradeCtx) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return tc.filled
}

// readAction is the follow-up action a context read names, "" for none
// ("activate (local)" → activate, "price 280 → activate" → activate).
func readAction(read string) string {
	for _, a := range []string{"activate", "exit", "sl_hit", "target_hit", "move", "safe_book", "cancel"} {
		if strings.Contains(read, a) {
			if a == "move" {
				return string(model.TGMoveSL)
			}
			return a
		}
	}
	return ""
}

// addPrice records a caller's price post. It reports whether it confirms
// the call: at or above the entry, and no confirmation sent, the call not
// active or closed. A confirming post marks the confirmation sent.
func (cs *contexts) addPrice(tc *tradeCtx, m inMsg, price int64) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	tc.msgIDs[m.MsgID] = true
	tc.prices = append(tc.prices, price)
	confirm := price >= tc.call.TriggerPaise && tc.canActivate()
	read := "price " + rupees(price)
	if confirm {
		tc.confirmSent = true
		read += " → activate"
	}
	tc.msgs = append(tc.msgs, ctxMsg{MsgID: m.MsgID, At: m.Sent, Text: m.Text, Read: read})
	return confirm
}

// canActivate: an activate would still mean something: it buys a waiting
// call, or confirms a trade bought on price (held, never confirmed), so
// its stop loss ends the call. The caller holds
// cs.mu.
func (tc *tradeCtx) canActivate() bool {
	return !tc.confirmSent && !tc.active && !tc.closed
}

// claimActivate marks the confirmation sent if it may be; false = drop it.
func (cs *contexts) claimActivate(tc *tradeCtx) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if !tc.canActivate() {
		return false
	}
	tc.confirmSent = true
	return true
}

// isClosed reports whether tc's call is over.
func (cs *contexts) isClosed(tc *tradeCtx) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return tc.closed
}

// outcome applies a stratengine event to the call's context.
// reArmWait is the arm window in an ARMED/REPLACED detail ("waits 90m").
var reArmWait = regexp.MustCompile(`\bwaits (\d+)m\b`)

// outcomeDetail is outcome with the event's detail: an ARMED or REPLACED
// detail gives the call's arm window.
func (cs *contexts) outcomeDetail(callKey, event, detail string, now time.Time) {
	cs.outcome(callKey, event, now)
	if event != TGEventArmed && event != TGEventReplaced {
		return
	}
	m := reArmWait.FindStringSubmatch(detail)
	if m == nil {
		return
	}
	mins, _ := strconv.Atoi(m[1])
	chat, id, ok := splitCallKey(callKey)
	if !ok {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for _, tc := range cs.byChat[chat] {
		if tc.call.MsgID == id {
			tc.armUntil = now.Add(time.Duration(mins) * time.Minute)
		}
	}
}

// applyOutcome is outcomeDetail for a whole outcome: its typed end of the
// arm window wins over the detail text, which an older stratengine sends.
func (cs *contexts) applyOutcome(o model.TGOutcome, at time.Time) {
	cs.outcomeDetail(o.CallKey, o.Event, o.Detail, at)
	chat, id, ok := splitCallKey(o.CallKey)
	if !ok || o.ArmUntil.IsZero() {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for _, tc := range cs.byChat[chat] {
		if tc.call.MsgID == id {
			tc.armUntil = o.ArmUntil
		}
	}
}

// lapsed: tc was not bought within its arm window. The caller holds cs.mu.
func (tc *tradeCtx) lapsed(now time.Time) bool {
	return !tc.held && !tc.armUntil.IsZero() && now.After(tc.armUntil)
}

// reactivable: tc was replaced by a newer call on its contract, its arm
// window still runs and no confirmation is on the way. The caller holds
// cs.mu.
func (tc *tradeCtx) reactivable(now time.Time) bool {
	return tc.closed && tc.superseded && !tc.confirmSent && now.Before(tc.armUntil)
}

func (cs *contexts) canComeBack(tc *tradeCtx, now time.Time) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return tc.reactivable(now)
}

// comeBack marks the confirmation of a replaced call sent if it may be.
func (cs *contexts) comeBack(tc *tradeCtx, now time.Time) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if !tc.reactivable(now) {
		return false
	}
	tc.confirmSent = true
	return true
}

// isRebuy reports whether a confirmation would buy tc's call again after
// its first trade.
func (cs *contexts) isRebuy(tc *tradeCtx) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return tc.rebuy && !tc.held
}

func (cs *contexts) outcome(callKey, event string, now time.Time) {
	chat, id, ok := splitCallKey(callKey)
	if !ok {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	for _, tc := range cs.byChat[chat] {
		if tc.call.MsgID == id {
			tc.apply(event, now)
			cs.shadow(tc, event, now)
			return
		}
	}
}

// apply updates tc for one stratengine event. The caller holds cs.mu.
func (tc *tradeCtx) apply(event string, now time.Time) {
	switch event {
	case TGEventArmed, TGEventReplaced:
		// stratengine armed the call again (an edit of a dropped or
		// replaced call): it is live, so its replies are read again and it
		// waits for a new confirmation.
		// REPLACED always waits for a new confirmation, whatever was
		// confirmed before.
		// A held context armed again is a call re-armed after its trade
		// (buy-on-price stop or "wait for price"), its EXIT maybe still on
		// the way.
		// An ARMED from before the entry or close (published out of
		// order) re-opens nothing.
		reopen := (tc.closed && !now.Before(tc.closeAt)) || (tc.held && now.After(tc.heldAt))
		if reopen {
			tc.rebuy = tc.rebuy || tc.held
			tc.closed, tc.closeAt, tc.queued, tc.superseded = false, time.Time{}, nil, false
		}
		if now.After(tc.armedAt) {
			tc.armedAt = now
		}
		if reopen || event == TGEventReplaced {
			tc.active, tc.held, tc.filled, tc.confirmSent = false, false, false, false
		}
	case TGEventActive:
		tc.active = true
	case TGEventConfirmedHeld:
		tc.active = true
		return // still held
	case TGEventEntered:
		tc.held = true
		if now.After(tc.heldAt) {
			tc.heldAt = now
		}
	case TGEventFilled:
		tc.held, tc.filled = true, true
		if now.After(tc.heldAt) {
			tc.heldAt = now
		}
	case TGEventExit, TGEventDropped, TGEventRefused, TGEventEntryRefused, TGEventSuperseded:
		if now.Before(tc.armedAt) {
			return // from before the call was armed again
		}
		if !tc.closed {
			tc.closed, tc.closeAt = true, now
		}
		tc.superseded = event == TGEventSuperseded
		if tc.superseded {
			tc.confirmSent = false
		}
	case TGEventFollowUpIgnored:
		// stratengine did not take the follow-up (e.g. an activate before
		// the call was armed): a later price post may confirm again.
		tc.confirmSent = false
	case TGEventFirstTick, TGEventPastCheck, TGEventPastFalling, TGEventBookSkipped, TGEventLevelsMissing, TGEventLevelsReady, "TARGETS_SET":
		return // not a state
	case TGEventWaitPrice:
		tc.confirmSent = false // the caller took it back: a later Active counts
	}
	tc.state = event
}

// stratengine's outcome events the context follows (TGOutcome.Event).
const (
	TGEventArmed           = "ARMED"
	TGEventReplaced        = "REPLACED"
	TGEventSuperseded      = "SUPERSEDED"
	TGEventParked          = "PARKED"
	TGEventActive          = "ACTIVE"
	TGEventEntered         = "ENTERED"
	TGEventFilled          = "FILLED"
	TGEventExit            = "EXIT"
	TGEventDropped         = "DROPPED"
	TGEventRefused         = "REFUSED"
	TGEventEntryRefused    = "ENTRY_REFUSED"
	TGEventFollowUpIgnored = "FOLLOW_UP_IGNORED"
	TGEventFirstTick       = "FIRST_TICK"
	TGEventConfirmedHeld   = "CONFIRMED_IN_TRADE"
	TGEventPastCheck       = "PAST_CHECK"
	TGEventPastFalling     = "PAST_FALLING"
	TGEventBookSkipped     = "BOOK_SKIPPED"
	TGEventWaitPrice       = "WAIT_PRICE"
	TGEventLevelsMissing   = "LEVELS_MISSING"
	TGEventLevelsReady     = "LEVELS_READY"
)

// ctxHeader starts a trade-context block; Read puts the new message after
// it instead of treating it as a replied-to message.
const ctxHeader = "Trade context"

// prompt is tc as the LLM reads it, newest message last.
func (cs *contexts) prompt(tc *tradeCtx, link ctxLink) string {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	c := tc.call
	var b strings.Builder
	b.WriteString(ctxHeader + "\n")
	fmt.Fprintf(&b, "Call %s (msg %d): BUY %s %d %s above %s SL %s", hhmm(c.SentAt), c.MsgID, c.Underlying, c.Strike, c.OptionType, rupees(c.TriggerPaise), rupees(c.SLPaise))
	if c.SLDefault {
		b.WriteString(" (our default)")
	}
	if len(c.Targets) > 0 {
		ts := make([]string, len(c.Targets))
		for i, t := range c.Targets {
			ts[i] = rupees(t)
		}
		b.WriteString(" targets " + strings.Join(ts, ","))
		if c.TargetsDefault {
			b.WriteString(" (our default)")
		}
	}
	b.WriteString("\nOur state: " + tc.stateText() + "\n")
	b.WriteString("Caller price posts: " + pricesText(tc.prices) + "\n")
	msgs := tc.msgs
	if len(msgs) > ctxMsgsKept {
		msgs = msgs[len(msgs)-ctxMsgsKept:]
	}
	if len(msgs) > 0 {
		b.WriteString("Earlier messages:\n")
		for _, m := range msgs {
			fmt.Fprintf(&b, "%s %q → %s\n", hhmm(m.At), clip(m.Text, 160), m.Read)
		}
	}
	switch link {
	case linkReply:
		b.WriteString("The new message replies to this call's thread.")
	case linkScored:
		b.WriteString("The new message replies to nothing; the chat has several open calls and its contract, price or \"Active\" fits this one.")
	case linkGuess:
		b.WriteString("The new message replies to nothing and the chat has several open calls; this is only the one posted last. Other open calls:\n")
		for _, o := range cs.byChat[c.ChatID] {
			if o != tc && !o.closed {
				fmt.Fprintf(&b, "- msg %d: BUY %s %d %s above %s, %s\n", o.call.MsgID, o.call.Underlying, o.call.Strike, o.call.OptionType, rupees(o.call.TriggerPaise), o.stateText())
			}
		}
		b.WriteString("Set about_call true only if the message is clearly about this call and not one of the others.")
	default:
		b.WriteString("The new message replies to nothing; this is the chat's latest open call.")
	}
	return b.String()
}

// stateText says where the call stands. The caller holds cs.mu.
func (tc *tradeCtx) stateText() string {
	switch {
	case tc.closed:
		return "closed (" + tc.state + ")"
	case tc.held:
		return "bought, position open"
	case tc.active || tc.confirmSent:
		return "confirmed, buying"
	}
	return "waiting for the caller to confirm the entry"
}

// pricesText is "none" or "280 … 350 (9 posts)".
func pricesText(p []int64) string {
	switch len(p) {
	case 0:
		return "none"
	case 1:
		return rupees(p[0])
	}
	return fmt.Sprintf("%s … %s (%d posts)", rupees(p[0]), rupees(p[len(p)-1]), len(p))
}

func hhmm(t time.Time) string {
	if t.IsZero() {
		return "--:--"
	}
	return t.In(time.Local).Format("15:04")
}

// clip shortens s to n runes on one line.
func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// rePricePost is a caller's bare price post: one number, no letters
// ("➡️280🔥🔥🔥", "104 🔥🔥🔥").
var rePricePost = regexp.MustCompile(`^[^\pL\d]*(\d+(?:\.\d+)?)[^\pL\d]*$`)

// pricePost returns the premium (paise) of a bare price post, 0 if text is
// not one.
func pricePost(text string) int64 {
	m := rePricePost.FindStringSubmatch(text)
	if m == nil {
		return 0
	}
	return toPaise(m[1])
}

// reCtxWords mark a message that replies to nothing as worth reading
// with the chat's open context, besides llmKeywords.
var reCtxWords = regexp.MustCompile(`(?i)\bactive\b`)

// parkedCtxAge is how far back load looks for parked calls: stratengine
// drops them after as long (parkMaxAge).
const parkedCtxAge = 3 * 24 * time.Hour

// load reopens today's calls that were armed, held or parked and not
// closed, with their linked replies, after a restart. Of earlier days only
// calls parked for a later session (BTST) come back.
func (cs *contexts) load(j *Journal, chats []int64, defs Defaults, now time.Time) (int, error) {
	if j == nil {
		return 0, nil
	}
	y, mo, d := now.In(time.Local).Date()
	day := time.Date(y, mo, d, 0, 0, 0, 0, time.Local)
	n := 0
	for _, chat := range chats {
		rows, err := j.since(chat, now.Add(-parkedCtxAge).UTC())
		if err != nil {
			return n, err
		}
		var open []*tradeCtx
		seen := make(map[int]bool) // calls the shadow compared
		for _, r := range rows {
			if r.verdict == VerdictSent {
				c, ok := r.call(chat, defs)
				earlier := r.sent.Before(day)
				if ok && !earlier && !seen[r.msgID] {
					seen[r.msgID] = true
					cs.shadowReopen(c, r.outcome, r.sent)
				}
				if !ok || (earlier && !slices.Contains(outcomeEvents(r.outcome), TGEventParked)) {
					continue
				}
				evs := timedOutcome(r.outcome, c.MsgID, r.sent, time.Local)
				tc := &tradeCtx{call: c, msgIDs: map[int]bool{c.MsgID: true}, verified: true, w: newCtxWorker()}
				if earlier {
					// Outcomes carry no date: the day of each is unknown.
					for _, ev := range evs {
						tc.apply(ev.event, now)
					}
				} else {
					sort.SliceStable(evs, func(a, b int) bool { return evs[a].at.Before(evs[b].at) })
					for _, ev := range evs {
						tc.apply(ev.event, ev.at)
						if until := armWindow(ev); !until.IsZero() && (ev.event == TGEventArmed || ev.event == TGEventReplaced) {
							tc.armUntil = until
						}
					}
				}
				if !reopen(evs) && (earlier || !tc.reactivable(now)) {
					continue
				}
				tc.sm = replayState(r.outcome, c.MsgID, r.sent, time.Local)
				open = append(open, tc)
				continue
			}
			for _, tc := range open {
				if r.replyTo != 0 && tc.msgIDs[r.replyTo] {
					tc.msgIDs[r.msgID] = true
					m := ctxMsg{At: r.sent, Text: r.text, Read: strings.ToLower(r.verdict)}
					if p := pricePost(r.text); p > 0 {
						tc.prices = append(tc.prices, p)
						m.Read = "price " + rupees(p)
					}
					tc.msgs = append(tc.msgs, m)
					break
				}
			}
		}
		cs.mu.Lock()
		known := make(map[int]bool)
		for _, tc := range cs.byChat[chat] {
			known[tc.call.MsgID] = true
		}
		for _, tc := range open {
			// A chat removed and added again still has its contexts.
			if !known[tc.call.MsgID] {
				cs.byChat[chat] = append(cs.byChat[chat], tc)
				n++
			}
		}
		cs.mu.Unlock()
	}
	return n, nil
}

// reopen: a call's events, in the order they happened, leave it armed, held
// or parked. After its end only being armed or parked again opens it.
func reopen(evs []timedEvent) bool {
	evs = slices.Clone(evs)
	slices.SortStableFunc(evs, func(a, b timedEvent) int { return a.at.Compare(b.at) })
	live, over := false, false
	for _, ev := range evs {
		switch ev.event {
		case TGEventArmed, TGEventReplaced, TGEventParked:
			live, over = true, false
		case TGEventEntered, TGEventActive:
			live = true
		case TGEventExit, TGEventDropped, TGEventRefused, TGEventEntryRefused, TGEventSuperseded:
			over = true
		}
	}
	return live && !over
}

// outcomeEvents are the events of an outcome column ("15:04:05 EVENT
// +12ms: detail | ...").
func outcomeEvents(outcome string) []string {
	var out []string
	for _, line := range strings.Split(outcome, " | ") {
		f := strings.Fields(line)
		if len(f) >= 2 {
			out = append(out, strings.TrimSuffix(f[1], ":"))
		}
	}
	return out
}

// journalRow is one logged message, for load.
type journalRow struct {
	msgID, replyTo int
	sent           time.Time
	text, llm      string
	verdict        string
	outcome        string
}

// call rebuilds the published call of a SENT row.
func (r journalRow) call(chat int64, defs Defaults) (model.TGSignal, bool) {
	rx, err := Parse(r.text)
	c, err := withDefaultSL(rx, err, defs)
	if err != nil && r.llm != "" {
		var res LLMResult
		if json.Unmarshal([]byte(r.llm), &res) == nil && res.Kind == "new_call" {
			c = llmWithDefaultSL(res, defs).Call()
			err = c.Validate()
		}
	}
	c = withDefaultTargets(c, defs)
	c.ChatID, c.MsgID, c.SentAt, c.Text = chat, r.msgID, r.sent, r.text
	return c, err == nil
}

// since returns chat's messages sent at or after t, oldest first.
func (j *Journal) since(chat int64, t time.Time) ([]journalRow, error) {
	rows, err := j.db.Query(`SELECT msg_id, reply_to, sent_at, text, llm, verdict, outcome FROM messages
		WHERE chat_id = ? AND sent_at >= ? ORDER BY id`, chat, t)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []journalRow
	all := map[int][]string{} // every row's outcome, per message
	for rows.Next() {
		var r journalRow
		var sent sql.NullTime
		if err := rows.Scan(&r.msgID, &r.replyTo, &sent, &r.text, &r.llm, &r.verdict, &r.outcome); err != nil {
			return out, err
		}
		r.sent = sent.Time
		if r.outcome != "" {
			all[r.msgID] = append(all[r.msgID], r.outcome)
		}
		out = append(out, r)
	}
	// A call's events may sit on later rows of its message (journals
	// written before AddOutcome kept them on the call row): its SENT rows
	// carry them all.
	for i := range out {
		if out[i].verdict == VerdictSent {
			out[i].outcome = strings.Join(all[out[i].msgID], " | ")
		}
	}
	return out, rows.Err()
}

// mailbox runs closures one at a time, in order, on a goroutine that
// exists only while there is work. push never blocks.
type mailbox struct {
	mu      sync.Mutex
	items   []func()
	running bool
}

func (b *mailbox) push(f func()) {
	b.mu.Lock()
	b.items = append(b.items, f)
	if !b.running {
		b.running = true
		go b.run()
	}
	b.mu.Unlock()
}

func (b *mailbox) run() {
	for {
		b.mu.Lock()
		if len(b.items) == 0 {
			b.running = false
			b.mu.Unlock()
			return
		}
		f := b.items[0]
		b.items[0] = nil
		b.items = b.items[1:]
		b.mu.Unlock()
		f()
	}
}
