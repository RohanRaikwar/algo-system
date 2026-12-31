package tgsignal

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"trading-systemv1/internal/tgsignal/lexicon"

	"trading-systemv1/internal/model"
)

// The router moves each message to the worker that owns it: the call's
// worker for a message in a trade context, else its chat's worker. A
// worker runs its messages in order, never waits for the LLM (the read
// goes to the scheduler and its result comes back as a new mailbox item),
// and code-only steps (price posts, "Active", fast exits) act at once.
//
// A message being read that may become a call is pending: replies to it
// (and edits of it) wait in the pending entry and are routed again once
// its read is decided, so a confirmation that arrives during the read is
// never lost.

// item is one message on its way through a worker.
type item struct {
	m     inMsg
	now   time.Time
	start time.Time
	entry Entry
	rx    model.TGSignal
	rxErr error
	call  bool // the regex reads a call
	// prevRead: for an edit of a message in a call's context, how the
	// original was read ("" if new).
	prevRead string
	// fragIDs: a call joined from split posts, every post's id (they link
	// to the call's trade context).
	fragIDs []int
}

// chat-path routes, decided when the message arrives.
type chatPath int

const (
	pathSkip   chatPath = iota // no trade words
	pathActive                 // "Active" replying to a call we did not publish
	pathRegex                  // no LLM: the regex decides
	pathCall                   // regex call: arm now, the LLM checks after
	pathLLM                    // only the LLM can read it
)

type router struct {
	h *handler

	mu      sync.Mutex
	pending map[string][]*item // "chat:msg" being read → messages held for it
	chats   map[int64]*mailbox

	busyMu sync.Mutex
	idle   *sync.Cond
	busy   int
}

func newRouter(h *handler) *router {
	r := &router{h: h, pending: make(map[string][]*item), chats: make(map[int64]*mailbox)}
	r.idle = sync.NewCond(&r.busyMu)
	return r
}

func (r *router) add(n int) {
	r.busyMu.Lock()
	r.busy += n
	if r.busy == 0 {
		r.idle.Broadcast()
	}
	r.busyMu.Unlock()
}

// waitIdle waits until every message and LLM read is settled (tests).
func (r *router) waitIdle() {
	r.busyMu.Lock()
	for r.busy > 0 {
		r.idle.Wait()
	}
	r.busyMu.Unlock()
}

// dispatch takes one Telegram message. It never blocks on the LLM.
func (r *router) dispatch(m inMsg, now time.Time) {
	h := r.h
	if !h.chats.has(m.ChatID) {
		return
	}
	photo := m.Photo != nil && !m.Edited && now.Sub(m.Sent) <= h.maxAge
	if m.Text == "" {
		if photo && h.newText(m, now) {
			// Recorded, never dropped silently, with what the image read does with it.
			entry := Entry{ChatID: m.ChatID, MsgID: m.MsgID, SentAt: m.Sent, Text: "(image)", ReceivedAt: now, Verdict: VerdictMedia, Reason: r.readImage(m, now)}
			r.offUpdate(func() { h.record(entry) })
		}
		return
	}
	if photo {
		r.readImage(m, now) // a captioned image: the caption runs as text too
	}
	if h.alreadyHandled(m) {
		return
	}
	if h.status != nil {
		h.status.message(now)
	}
	entry := Entry{ChatID: m.ChatID, MsgID: m.MsgID, ReplyTo: m.ReplyTo, Edited: m.Edited, SentAt: m.Sent, Text: m.Text, ReceivedAt: now}
	if age := now.Sub(m.Sent); age > h.maxAge {
		entry.Reason = fmt.Sprintf("%s old", age.Round(time.Second))
		if r.lateExitSell(m, entry, now) {
			return
		}
		// Posts of a downtime are for the journal, not the dashboard's
		// latest messages; a late exit is always shown.
		r.tooOld(m, entry, now, !m.Sent.Before(h.started))
		return
	}
	if m.Edited && !m.Posted.IsZero() && now.Sub(m.Posted) > maxEditAge && !h.ctxs.waits(m.ChatID, m.MsgID, now) {
		entry.Reason = fmt.Sprintf("edit of a message posted %s ago", now.Sub(m.Posted).Round(time.Minute))
		r.tooOld(m, entry, now, false)
		return
	}
	if !h.newText(m, now) {
		return
	}
	it := r.newItem(m, now, entry)
	r.add(1)
	if r.fragment(it) {
		return
	}
	r.route(it)
}

// newItem parses m once (isCall would parse again).
func (r *router) newItem(m inMsg, now time.Time, entry Entry) *item {
	h := r.h
	it := &item{m: m, now: now, start: time.Now(), entry: entry}
	raw, rawErr := Parse(m.Text)
	it.call = rawErr == nil || errors.Is(rawErr, ErrNoSL)
	it.rx, it.rxErr = withDefaultSL(raw, rawErr, h.defs)
	if it.rxErr == nil {
		it.rx = withDefaultTargets(it.rx, h.defs)
	}
	it.entry.Regex = regexView(it.rx, it.rxErr)
	return it
}

// fragment offers it to the fragment buffer. A complete call clears its
// chat's fragments. A part that completes a call joined with earlier
// parts either becomes that call (it is the post that says BUY) or, when
// another post says BUY, routes that post as the call and is recorded as
// its context: fragment then reports true and it needs nothing more.
func (r *router) fragment(it *item) bool {
	h := r.h
	if h.frags == nil || it.m.Edited {
		return false
	}
	if it.call {
		h.frags.clear(it.m.ChatID)
		return false
	}
	if _, link := h.ctxs.link(it.m, it.now); link == linkReply {
		return false // a reply in a call's trade context
	}
	f, ok := fragmentOf(it.m, it.m.Text, false, it.now)
	if !ok {
		return false
	}
	a, ok := h.frags.add(f)
	if !ok {
		if f.callText() && h.img != nil {
			// A call text after its screenshot: read the screenshot now.
			if pm, ok := h.frags.takePhoto(it.m.ChatID, it.now); ok {
				r.queueImage(pm, it.now)
			}
		}
		return false
	}
	if a.base.MsgID == it.m.MsgID {
		r.becomeJoined(it, a)
		return false
	}
	r.routeJoined(a, it.now)
	r.finish(it, decision{verdict: VerdictContext, reason: fmt.Sprintf("part of call %d, joined from %d posts", a.base.MsgID, a.parts)}, "")
	return true
}

// becomeJoined turns it into the call joined from a.
func (r *router) becomeJoined(it *item, a assembled) {
	m := it.m
	m.Text = a.text
	joined := r.newItem(m, it.now, it.entry)
	joined.entry.Text = a.text
	joined.start = it.start
	joined.fragIDs = a.ids
	*it = *joined
	log.Printf("[tgsignal] 🧩 call %d:%d joined from %d posts %v", m.ChatID, m.MsgID, a.parts, a.ids)
}

// routeJoined routes a's BUY post again, as the joined call.
func (r *router) routeJoined(a assembled, now time.Time) {
	m := a.base
	m.Text = a.text
	entry := Entry{ChatID: m.ChatID, MsgID: m.MsgID, ReplyTo: m.ReplyTo, SentAt: m.Sent, Text: a.text, ReceivedAt: now}
	it := r.newItem(m, now, entry)
	it.fragIDs = a.ids
	log.Printf("[tgsignal] 🧩 call %d:%d joined from %d posts %v", m.ChatID, m.MsgID, a.parts, a.ids)
	r.add(1)
	r.route(it)
}

// callGone handles a call the caller withdrew (its message edited into a
// non-call, or deleted). Not yet bought: the call is cancelled (a resting
// entry order is cancelled by stratengine). Bought: the position is kept
// and only reported; exits come from the caller's follow-ups as usual.
func (r *router) callGone(tc *tradeCtx, it *item, how string) {
	h := r.h
	callID := tc.call.MsgID
	switch {
	case h.ctxs.isClosed(tc):
		r.finish(it, decision{verdict: VerdictContext, reason: fmt.Sprintf("call %d %s (already closed)", callID, how)}, "")
	case h.ctxs.isFilled(tc):
		line := fmt.Sprintf("CALL_WITHDRAWN: call %s by the caller after our entry filled; position kept", how)
		log.Printf("[tgsignal] ⚠️ %d:%d %s", tc.call.ChatID, callID, line)
		h.noteOutcome(tc.call.ChatID, callID, line)
		if h.status != nil {
			h.status.verdict(VerdictContext, time.Now())
		}
		r.finish(it, decision{verdict: VerdictContext, reason: line, callMsgID: callID}, "")
	default:
		h.ctxs.add(tc, it.m, "cancel (call "+how+")")
		d := decision{verdict: VerdictFollowUp, reason: "call " + how + " by the caller", callMsgID: callID,
			followUp: &model.TGFollowUp{Action: model.TGCancel}}
		r.finish(it, r.publish(it, d), "")
	}
}

// callEdited handles an edit of a call's own message. The edit is read
// first (regex, else the LLM), then compared with the call:
//   - not bought: the same call changes nothing; new levels re-publish
//     the call as an edit (stratengine re-arms it); a cancel cancels; an
//     edit that is no call any more withdraws it (callGone);
//   - in the trade: an edit never changes the trade; only an edit that
//     says exit or cancel closes it.
//
// An edit that cannot be read keeps the call. It runs on tc's mailbox.
func (r *router) callEdited(tc *tradeCtx, it *item) {
	h := r.h
	switch {
	case h.ctxs.isClosed(tc) && !h.ctxs.canComeBack(tc, it.now):
		r.finish(it, decision{verdict: VerdictContext, reason: fmt.Sprintf("call %d edited (already closed)", tc.call.MsgID)}, "")
	case h.ctxs.isHeld(tc):
		r.editInTrade(tc, it)
	case it.call && it.rxErr == nil && sameCall(tc.call, it.rx) && !r.givesLevels(tc.call, it.rx):
		r.editSame(tc, it, "")
	case it.call && it.rxErr == nil && !h.llmOn():
		r.finish(it, r.publish(it, decideRegex(it.rx, it.rxErr)), "") // regex only, as any call
	case it.call && it.rxErr == nil:
		r.armFirst(it) // new levels: re-published as an edit, the LLM checks it
	case !h.llmOn():
		r.editUnread(tc, it, "no LLM")
	default:
		r.read(prioVerify, it, h.replyText(it.m), func(res LLMResult, err error) {
			tc.w.box.push(func() { r.editRead(tc, it, res, err) })
		})
	}
}

// editRead applies the LLM's reading of an edited call not yet bought.
func (r *router) editRead(tc *tradeCtx, it *item, res LLMResult, err error) {
	h := r.h
	if h.ctxs.isHeld(tc) || (h.ctxs.isClosed(tc) && !h.ctxs.canComeBack(tc, it.now)) {
		// Bought or closed while the LLM read: the rules of that state.
		english := r.readDone(it, res, err)
		r.finishEditInTrade(tc, it, res, err, english)
		return
	}
	if err != nil {
		r.readDone(it, res, err)
		r.editUnread(tc, it, "LLM: "+err.Error())
		return
	}
	switch res.Kind {
	case "new_call":
		english := r.readDone(it, res, err)
		lc := llmWithDefaultSL(res, h.defs).Call()
		switch {
		case lc.Underlying != "" && (normalizeUnderlying(lc.Underlying) != tc.call.Underlying || lc.Strike != tc.call.Strike || lc.OptionType != tc.call.OptionType):
			_ = english
			r.callGone(tc, it, fmt.Sprintf("edited to another contract (%s %d%s)", lc.Underlying, lc.Strike, lc.OptionType))
		case sameCall(tc.call, lc) && !r.givesLevels(tc.call, lc):
			r.editSame(tc, it, english)
		default:
			d := decide(it.rx, it.rxErr, llmWithDefaultSL(res, h.defs), nil)
			if d.call == nil {
				r.editUnreadAs(tc, it, english, "edit read but not usable: "+d.reason)
				return
			}
			d.reason = "call edited: " + d.reason
			r.finish(it, r.publish(it, d), english)
		}
	case "follow_up":
		r.contextRead(tc, linkReply, it, res, nil)
	default:
		r.readDone(it, res, err)
		r.callGone(tc, it, "edited away")
	}
}

// editInTrade: the call is bought. Only an edit that says exit or cancel
// acts; anything else is noted and the trade keeps its levels.
func (r *router) editInTrade(tc *tradeCtx, it *item) {
	h := r.h
	switch {
	case saysCancel(it.m.Text):
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGCancel}, "call edited to cancel")
	case saysExit(it.m.Text):
		r.fastExit(tc, it)
	case !h.llmOn() || it.call:
		r.finishEditInTrade(tc, it, LLMResult{}, nil, "")
	default:
		r.read(prioExit, it, h.replyText(it.m), func(res LLMResult, err error) {
			tc.w.box.push(func() {
				english := r.readDone(it, res, err)
				r.finishEditInTrade(tc, it, res, err, english)
			})
		})
	}
}

// finishEditInTrade sends an exit the edit's reading asks for, else notes
// the edit and keeps the trade.
func (r *router) finishEditInTrade(tc *tradeCtx, it *item, res LLMResult, err error, english string) {
	h := r.h
	callID := tc.call.MsgID
	if err == nil && res.Kind == "follow_up" && !h.ctxs.isClosed(tc) {
		switch a := model.TGFollowUpAction(res.Action); a {
		case model.TGExit, model.TGSLHit, model.TGTargetHit, model.TGCancel:
			d := decision{verdict: VerdictFollowUp, reason: "call edited to " + res.Action + ": " + res.Reason, callMsgID: callID, followUp: &model.TGFollowUp{Action: a}}
			h.ctxs.add(tc, it.m, string(a)+" (call edited)")
			r.finish(it, r.publish(it, d), english)
			return
		}
	}
	line := "CALL_EDITED_IN_TRADE: edit kept for the record, trade unchanged"
	if h.ctxs.isClosed(tc) {
		line = "call edited after it closed"
	}
	h.noteOutcome(tc.call.ChatID, callID, line)
	r.finish(it, decision{verdict: VerdictContext, reason: line, callMsgID: callID}, english)
}

// editSame: the edit reads as the same call (a link preview, a format
// change): nothing to do.
func (r *router) editSame(tc *tradeCtx, it *item, english string) {
	r.h.ctxs.add(tc, it.m, "call edited, same levels")
	r.finish(it, decision{verdict: VerdictContext, reason: "edit: same call, nothing changed", callMsgID: tc.call.MsgID}, english)
}

// editUnread keeps the call when its edit cannot be read.
func (r *router) editUnread(tc *tradeCtx, it *item, why string) {
	r.editUnreadAs(tc, it, "", why)
}

func (r *router) editUnreadAs(tc *tradeCtx, it *item, english, why string) {
	line := "CALL_EDIT_UNREAD: " + why + "; call kept"
	r.h.noteOutcome(tc.call.ChatID, tc.call.MsgID, line)
	r.finish(it, decision{verdict: VerdictContext, reason: line, callMsgID: tc.call.MsgID}, english)
}

// sameCall reports an edit that changes none of the call's levels: the
// contract, entry (and its range top), a stop read from the message, and the caller's
// targets (default levels on either side are not compared).
func sameCall(old, edit model.TGSignal) bool {
	if edit.Underlying != "" && (normalizeUnderlying(edit.Underlying) != old.Underlying || edit.Strike != old.Strike || edit.OptionType != old.OptionType) {
		return false
	}
	if edit.TriggerPaise != old.TriggerPaise {
		return false
	}
	// A range top only the regex reads: an edit without one (the LLM's
	// reading) does not change it.
	if edit.EntryHighPaise != 0 && edit.EntryHighPaise != old.EntryHighPaise {
		return false
	}
	if !edit.SLDefault && !old.SLDefault && edit.SLPaise != old.SLPaise {
		return false
	}
	if !edit.TargetsDefault && !old.TargetsDefault && len(edit.Targets) > 0 && !slices.Equal(edit.Targets, old.Targets) {
		return false
	}
	return true
}

// deleted handles messages the caller deleted in chat: a deleted call is
// withdrawn (callGone); a deleted message in a call's thread is noted.
func (r *router) deleted(chat int64, ids []int, now time.Time) {
	h := r.h
	if !h.chats.has(chat) {
		return
	}
	for _, id := range ids {
		if tc := h.ctxs.byCall(chat, id); tc != nil {
			m := inMsg{ChatID: chat, MsgID: id, Sent: now, Text: "(deleted)"}
			it := &item{m: m, now: now, start: time.Now(),
				entry: Entry{ChatID: chat, MsgID: id, SentAt: now, Text: m.Text, ReceivedAt: now}}
			r.add(1)
			tc.w.box.push(func() { r.callGone(tc, it, "deleted") })
			continue
		}
		id := id
		r.offUpdate(func() { h.noteOutcome(chat, id, "DELETED by the caller") })
	}
}

// checkEditedFollowUp reports an edit of a follow-up that already acted
// when the edit reads differently ("Active" → "not active yet"). Nothing
// is undone: the order may already be at the broker.
func (r *router) checkEditedFollowUp(it *item, d decision) {
	was := readAction(it.prevRead)
	if !it.m.Edited || was == "" {
		return
	}
	now := ""
	if d.followUp != nil {
		now = string(d.followUp.Action)
	}
	if now == was {
		return
	}
	if now == "" {
		now = "no action"
	}
	line := fmt.Sprintf("FOLLOW_UP_EDITED: was %s, edit reads %s — earlier action NOT undone, check the trade", was, now)
	log.Printf("[tgsignal] ⚠️ %d:%d %s", it.m.ChatID, it.m.MsgID, line)
	r.h.noteOutcome(it.m.ChatID, it.m.MsgID, line)
	if r.h.status != nil {
		r.h.status.verdict(VerdictContext, time.Now())
	}
}

// offUpdate runs log-only work (journal, dashboard) off the Telegram
// update goroutine, so a slow disk never delays the next update.
func (r *router) offUpdate(fn func()) {
	r.add(1)
	go func() {
		defer r.add(-1)
		fn()
	}()
}

func msgKey(chat int64, id int) string { return model.TGMsgKey(chat, id) }

// route sends it to its worker, or holds it behind a pending read.
func (r *router) route(it *item) {
	m := it.m
	r.mu.Lock()
	if held, ok := r.heldBy(m); ok {
		r.pending[held] = append(r.pending[held], it)
		r.mu.Unlock()
		return
	}
	// The call message itself edited: read the edit and compare it with
	// the call (callEdited). A closed call edited into a call again goes
	// the normal way below: the caller re-arms it.
	if m.Edited {
		if tc := r.h.ctxs.byCall(m.ChatID, m.MsgID); tc != nil && !(it.call && r.h.ctxs.isClosed(tc)) {
			r.mu.Unlock()
			tc.w.box.push(func() { r.callEdited(tc, it) })
			return
		}
	}
	// A message in a call's trade context needs nothing else: check it
	// before the journal read below.
	if tc, link, label := r.h.ctxs.linkLabel(m, it.now); tc != nil && !it.call {
		it.entry.Link = label
		r.mu.Unlock()
		if m.Edited {
			it.prevRead = r.h.ctxs.lastReadOf(tc, m.MsgID)
		}
		tc.w.box.push(func() { r.inContext(tc, link, it) })
		return
	}
	r.mu.Unlock()
	replyCall := m.ReplyTo != 0 && r.h.replyToCall(m) // journal read, outside the lock
	r.mu.Lock()
	if held, ok := r.heldBy(m); ok { // a read may have started meanwhile
		r.pending[held] = append(r.pending[held], it)
		r.mu.Unlock()
		return
	}
	path := r.chatPath(it, replyCall)
	if path == pathCall || path == pathLLM || (path == pathRegex && it.call) {
		if _, ok := r.pending[msgKey(m.ChatID, m.MsgID)]; !ok {
			r.pending[msgKey(m.ChatID, m.MsgID)] = nil
		}
	}
	box := r.chats[m.ChatID]
	if box == nil {
		box = &mailbox{}
		r.chats[m.ChatID] = box
	}
	r.mu.Unlock()
	box.push(func() { r.inChat(it, path, replyCall) })
}

// heldBy is the pending read m must wait for: the message it replies to,
// or, for an edit, the message itself. The caller holds r.mu.
func (r *router) heldBy(m inMsg) (string, bool) {
	if m.ReplyTo != 0 {
		if k := msgKey(m.ChatID, m.ReplyTo); r.has(k) {
			return k, true
		}
	}
	if m.Edited {
		if k := msgKey(m.ChatID, m.MsgID); r.has(k) {
			return k, true
		}
	}
	return "", false
}

func (r *router) has(k string) bool { _, ok := r.pending[k]; return ok }

// release ends m's pending read and routes the messages held for it.
func (r *router) release(m inMsg) {
	k := msgKey(m.ChatID, m.MsgID)
	r.mu.Lock()
	held := r.pending[k]
	delete(r.pending, k)
	r.mu.Unlock()
	for _, x := range held {
		r.route(x)
	}
}

func (r *router) chatPath(it *item, replyCall bool) chatPath {
	h := r.h
	switch {
	case saysActive(it.m.Text) && replyCall:
		return pathActive
	case !h.llmOn():
		return pathRegex
	case it.call && it.rxErr == nil:
		return pathCall
	case !needsLLM(it.m.Text, replyCall):
		return pathSkip
	}
	return pathLLM
}

// inChat handles a message outside every trade context. It runs on the
// chat's mailbox.
func (r *router) inChat(it *item, path chatPath, replyCall bool) {
	h := r.h
	switch path {
	case pathSkip:
		d := decision{verdict: VerdictSkipped, reason: "no trade words"}
		if it.rxErr == nil { // cannot happen with the keyword list; never drop a call silently
			d = decideRegex(it.rx, it.rxErr)
		}
		r.finish(it, r.publish(it, d), "")
	case pathActive:
		r.finish(it, r.publish(it, activeReply()), "")
	case pathRegex:
		r.finish(it, r.publish(it, decideRegex(it.rx, it.rxErr)), "")
		r.release(it.m)
	case pathCall:
		if h.chats.buysOnPrice(it.m.ChatID) && h.llmOn() {
			r.verifyFirst(it)
			return
		}
		r.armFirst(it)
	case pathLLM:
		prio := prioNoise
		if replyCall {
			prio = prioConfirm
		} else if reContract.MatchString(strings.ToUpper(it.m.Text)) {
			prio = prioNew
		}
		r.read(prio, it, h.replyText(it.m), func(res LLMResult, err error) {
			r.chatBox(it.m.ChatID).push(func() {
				english := r.readDone(it, res, err)
				d := decide(it.rx, it.rxErr, llmWithDefaultSL(res, h.defs), err)
				switch err {
				case ErrLLMStale:
					d = decision{verdict: VerdictStale, reason: err.Error()}
				case ErrLLMDaySaved:
					d = decideRegex(it.rx, it.rxErr)
					d.reason = "LLM skipped (day budget kept for trade reads); " + d.reason
				}
				r.finish(it, r.publish(it, d), english)
				r.release(it.m)
			})
		})
	}
}

func (r *router) chatBox(chat int64) *mailbox {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.chats[chat]
}

// armFirst publishes a regex call at once and sends it to the LLM to
// check. The call buys only after the check agrees: a confirmation (read
// by code or by the LLM) that comes first is held until then. A
// disagreement cancels the call; an LLM failure keeps it (keptLLMDown).
// The LLM usually has seconds to minutes before the caller confirms, so
// the hold rarely delays an order.
func (r *router) armFirst(it *item) {
	h := r.h
	c := it.rx
	c.Source = "REGEX_FIRST"
	tc, ver, err := r.publishCall(it, c, false)
	if err != nil {
		r.finish(it, decision{verdict: VerdictError, reason: "publish: " + err.Error()}, "")
		r.release(it.m)
		return
	}
	r.release(it.m)
	wait := r.afterVerifyMax(&tc.w.box, func() { r.verifyOver(tc, ver, it) })
	r.read(prioVerify, it, h.replyText(it.m), func(res LLMResult, err error) {
		tc.w.box.push(func() {
			wait.end()
			r.verified(tc, ver, it, res, err)
		})
	})
}

// verifyWait bounds one wait for a call's LLM check. over is touched only
// on the mailbox the wait runs on.
type verifyWait struct {
	timer *time.Timer
	over  bool
}

// end stops the wait: the check answered.
func (w *verifyWait) end() {
	w.over = true
	if w.timer != nil {
		w.timer.Stop()
	}
}

// afterVerifyMax runs f on box when the check has not answered (end) within
// verifyMax.
func (r *router) afterVerifyMax(box *mailbox, f func()) *verifyWait {
	w := &verifyWait{}
	if d := r.h.verifyMax; d > 0 {
		w.timer = time.AfterFunc(d, func() {
			box.push(func() {
				if !w.over {
					w.over = true
					f()
				}
			})
		})
	}
	return w
}

// verifyOver ends the wait for a slow check: the regex read stands, as in
// an outage, and held confirmations go out. The check goes on; a late
// disagreement cancels the call unless it was confirmed or bought
// (verified).
func (r *router) verifyOver(tc *tradeCtx, ver int, it *item) {
	h := r.h
	queued, ok := h.ctxs.verify(tc, ver)
	if !ok {
		return // edited or closed since
	}
	why := fmt.Sprintf("LLM_DOWN_KEPT: no LLM check within %s", h.verifyMax)
	log.Printf("[tgsignal] ⚠️ call %d:%d %s", it.m.ChatID, it.m.MsgID, why)
	for _, q := range queued {
		r.sendActivate(tc, q, "held confirmation, LLM check too slow")
	}
	h.noteOutcome(it.m.ChatID, it.m.MsgID, why)
}

// verifyFirst handles a regex call on a buy-on-price channel. Nothing
// waits for the caller there (the first tick at the entry buys), so the
// call is published only after the LLM check, with the LLM's stop and
// targets when the regex had defaults. An LLM failure, or no answer within
// verifyMax, publishes the regex call (an outage is no disagreement); a
// disagreement drops it, or cancels it when it was published already.
func (r *router) verifyFirst(it *item) {
	h := r.h
	if h.prepare != nil {
		c := it.rx
		c.ChatID, c.MsgID, c.ReceivedAt, c.Text = it.m.ChatID, it.m.MsgID, it.now, it.m.Text
		h.prepare(c)
	}
	box := r.chatBox(it.m.ChatID)
	var early *tradeCtx // published before the check answered
	var ver int
	wait := r.afterVerifyMax(box, func() {
		c := it.rx
		c.Source = "REGEX_FIRST"
		tc, v, err := r.publishCall(it, c, true)
		if err != nil {
			return // the check's answer tries again
		}
		early, ver = tc, v
		log.Printf("[tgsignal] ⚠️ call %d:%d published on the regex: no LLM check within %s", it.m.ChatID, it.m.MsgID, h.verifyMax)
		h.noteOutcome(it.m.ChatID, it.m.MsgID, fmt.Sprintf("LLM_DOWN_KEPT: no LLM check within %s", h.verifyMax))
		r.release(it.m)
	})
	r.read(prioVerify, it, h.replyText(it.m), func(res LLMResult, err error) {
		box.push(func() {
			wait.end()
			if early != nil {
				early.w.box.push(func() { r.verified(early, ver, it, res, err) })
				return
			}
			english := r.readDone(it, res, err)
			lr := llmWithDefaultSL(res, h.defs)
			d := decide(it.rx, it.rxErr, lr, err)
			if err == nil && d.call != nil && d.call.Source == "AGREE" {
				if lc := lr.Call(); d.call.SLDefault && !lc.SLDefault && r.takesStop(it.m.ChatID, *d.call, lc.SLPaise) {
					d.call.SLPaise, d.call.SLDefault = lc.SLPaise, false
				}
				if t := r.callerTargets(it.m.ChatID, *d.call, res.Call().Targets); t != nil {
					d.call.Targets, d.call.TargetsDefault = t, false
				}
			}
			d.reason = "buy on price, LLM checked first: " + d.reason
			r.finish(it, r.publish(it, d), english)
			r.release(it.m)
		})
	})
}

// verified applies the LLM's check of a call armed on the regex.
func (r *router) verified(tc *tradeCtx, ver int, it *item, res LLMResult, err error) {
	h := r.h
	english := r.readDone(it, res, err)
	d := decide(it.rx, it.rxErr, llmWithDefaultSL(res, h.defs), err)
	if err == nil && d.call != nil && d.call.Source == "AGREE" {
		d.call.Source = "REGEX_FIRST"
		d.reason = "armed on regex, " + d.reason
		if lc := llmWithDefaultSL(res, h.defs).Call(); d.call.SLDefault && !lc.SLDefault {
			r.betterStop(it, *d.call, lc.SLPaise)
		}
		if t := r.callerTargets(it.m.ChatID, *d.call, res.Call().Targets); t != nil {
			// The pattern read missed the caller's targets: give the
			// armed (or already bought) call the LLM's.
			f := model.TGFollowUp{ChatID: it.m.ChatID, MsgID: it.m.MsgID, ReplyToMsgID: it.m.MsgID,
				Action: model.TGSetTargets, Targets: t, ReceivedAt: it.now, Text: it.m.Text}
			if perr := h.publishFollowUp(f); perr != nil {
				log.Printf("[tgsignal] 🚨 publish LLM targets %s: %v", f.Key(), perr)
			} else {
				d.reason += fmt.Sprintf("; targets from LLM %v", t)
				log.Printf("[tgsignal] 🎯 call %d:%d takes the LLM's targets %v (regex read %v)", it.m.ChatID, it.m.MsgID, t, d.call.Targets)
			}
		}
		if queued, ok := h.ctxs.verify(tc, ver); ok {
			for _, q := range queued {
				r.sendActivate(tc, q, "held confirmation, call verified")
			}
		}
		r.finish(it, d, english)
		return
	}
	if err != nil {
		// The LLM could not read it (every provider down, bad replies,
		// timeout): that is no disagreement. The regex read is complete
		// (pathCall needs rxErr == nil), and the call still buys only on
		// the caller's confirmation, so it is kept rather than lost.
		r.keptLLMDown(tc, ver, it, err, english)
		return
	}
	why := d.reason
	if d.verdict == VerdictSent || d.verdict == VerdictFollowUp || d.verdict == VerdictNoise {
		d.verdict = VerdictDisagree
	}
	d.call, d.followUp = nil, nil
	switch {
	case h.ctxs.cancel(tc, ver, time.Now()):
		f := model.TGFollowUp{ChatID: it.m.ChatID, MsgID: it.m.MsgID, ReplyToMsgID: it.m.MsgID, Action: model.TGCancel, ReceivedAt: it.now, Text: it.m.Text}
		if perr := h.publishFollowUp(f); perr != nil {
			log.Printf("[tgsignal] 🚨 publish cancel %s: %v", f.Key(), perr)
		}
		d.reason = "armed on regex, cancelled: " + why
		log.Printf("[tgsignal] ✋ call %d:%d cancelled: %s", it.m.ChatID, it.m.MsgID, why)
	case h.ctxs.isConfirmed(tc):
		d.reason = "armed on regex, confirmed before the LLM check, position kept: " + why
		log.Printf("[tgsignal] ⚠️ call %d:%d: LLM check disagrees after the confirmation, position kept: %s", it.m.ChatID, it.m.MsgID, why)
		h.noteOutcome(it.m.ChatID, it.m.MsgID, "LLM_DISAGREE: confirmed before the LLM check, position kept: "+why)
		if h.status != nil {
			h.status.verdict(VerdictDisagree, time.Now())
		}
	default:
		d.reason = "armed on regex, not cancelled (held, closed or edited since): " + why
	}
	r.finish(it, d, english)
}

// keptLLMDown keeps a call armed on the regex when its LLM check failed:
// held confirmations are released as for a verified call.
func (r *router) keptLLMDown(tc *tradeCtx, ver int, it *item, err error, english string) {
	h := r.h
	why := "LLM: " + err.Error()
	d := decision{verdict: VerdictSent, reason: "armed on regex, LLM unavailable (" + why + "), kept"}
	queued, ok := h.ctxs.verify(tc, ver)
	if !ok {
		d.reason = "armed on regex, LLM unavailable (" + why + "), not kept (held, closed or edited since)"
	}
	log.Printf("[tgsignal] ⚠️ call %d:%d kept on the regex: %s", it.m.ChatID, it.m.MsgID, why)
	h.noteOutcome(it.m.ChatID, it.m.MsgID, "LLM_DOWN_KEPT: "+why)
	for _, q := range queued {
		r.sendActivate(tc, q, "held confirmation, call kept on the regex (LLM down)")
	}
	r.finish(it, d, english)
}

// reFastExit is a reply that only says to get out of the trade.
// reActivePrice is "Active 215", "Active @ ₹215", "215 active": the
// caller's confirmation with the entry price.
var reActivePrice = regexp.MustCompile(`(?i)^[^\pL\d]*(active( now)?\s*(@|at)?\s*₹?\s*\d+(\.\d+)?|₹?\d+(\.\d+)?\s*(par |pe )?active( now)?)[^\pL\d]*$`)

// reWaitPrice is the caller's "Wait for price": the whole message.
var reWaitPrice = regexp.MustCompile(`(?i)^[^\pL\d]*(wait (for|4) (the )?(price|entry|level)|(price|entry|level) ka wait( karo| kare?n?)?|wait karo|abhi (nahi|nhi|mat)( lena| lo)?)[^\pL\d]*$`)

var reFastExit = regexp.MustCompile(`(?i)^[^\pL\d]*(exit( now| kar ?do| karo)?|ctc exit|exit at cost|(jaldi )?niklo( bhai)?|nikal jao( abhi)?|(trailing )?sl hit|all targets? done)[^\pL\d]*$`)

// reExitAt is a whole message saying exit at the caller's price: "Exit
// 28-29", "Exit at 29", "EXIT @ 28.5". The price is the caller's; we sell
// at market at once.
var reExitAt = regexp.MustCompile(`(?i)^[^\pL\d]*exit\s*(?:at|@|near|around|on)?\s*\d+(?:\.\d+)?(?:\s*(?:-|–|/|to|or)\s*\d+(?:\.\d+)?)?[^\pL\d]*$`)

// callPrice reports whether price, posted without a reply, can be a
// premium of tc's call: from its stop up to twice its entry. An index
// level or a strike ("25950") is not.
func callPrice(tc *tradeCtx, price int64) bool {
	return price >= tc.call.SLPaise && price <= 2*tc.call.TriggerPaise
}

// reTargetStep is a whole message saying one numbered target is done:
// "FIRST TG DONE ✅", "2nd target hit", "T1 done", "Target 2 achieved".
// It is context only, never an exit: "all targets done" is not matched.
var reTargetStep = regexp.MustCompile(`(?i)^[^\pL\d]*((1st|2nd|3rd|[4-9]th|first|second|third|fourth|fifth)\s*(tg|tgt|trgt|target)|(tg|tgt|trgt|target|t)\s*-?\s*[1-9])\s*(done|hit|achieved|complete|completed|reached)[^\pL\d]*$`)

var (
	reSaysSLHit  = regexp.MustCompile(`(?i)\bsl hit\b`)
	reSaysTgtHit = regexp.MustCompile(`(?i)\btargets? done\b`)
)

// fastExitAction is the follow-up a fast exit sends.
func fastExitAction(text string) model.TGFollowUpAction {
	switch {
	case reSaysSLHit.MatchString(text):
		return model.TGSLHit
	case reSaysTgtHit.MatchString(text):
		return model.TGTargetHit
	}
	if a := lexExitAction(text); a != "" {
		return a
	}
	return model.TGExit
}

// auditAgrees reports whether the LLM's action matches a local one. The
// three exit actions all close the position, so they agree.
func auditAgrees(local, llm string) bool {
	exits := map[string]bool{"exit": true, "sl_hit": true, "target_hit": true}
	return local == llm || (exits[local] && exits[llm]) || (local == string(model.TGModifyEntry) && llm == string(model.TGSetTargets))
}

// Local formats of a reply in a call's thread: whole short messages only,
// so any extra words go to the LLM.
var (
	// reLocalCTC moves the stop to the entry: "Sl ctc kar lena", "SL cost".
	reLocalCTC = regexp.MustCompile(`(?i)^[^\pL\d]*(sl|stop ?loss) (ctc|cost|cost (pe|par)|at cost)( (kar|kr) (lena|lo|do|dena)| le aao| kar lijiye)?[^\pL\d]*$|^[^\pL\d]*ctc sl[^\pL\d]*$`)
	// reLocalSLAt moves the stop to a price: "sl 112 par le aao".
	reLocalSLAt = regexp.MustCompile(`(?i)^[^\pL\d]*(?:sl|stop ?loss) ?(?:₹|rs\.? ?)?(\d+(?:\.\d+)?) (?:pe|par|pr)( (?:kar|kr) (?:lena|lo|do|dena)| le aao| shift (?:kar|kr) (?:lena|lo|do))?[^\pL\d]*$`)
	// reLocalTargets gives the call its targets: "TGT 140/160",
	// "Target 140, 160", "new targets 180 220".
	reLocalTargets = regexp.MustCompile(`(?i)^[^\pL\d]*(?:new |revised |updated |next )?(?:targets?|tgts?|tg|trgt)\s*[:=\-–]?\s*((?:₹|rs\.? ?)?\d+(?:\.\d+)?(?:\s*(?:/|,|&|\s|and)\s*(?:₹|rs\.? ?)?\d+(?:\.\d+)?)*)[\s.!+]*$`)
	// reEntryModify is the caller's new entry for a call not yet bought:
	// "Entry modify 215", "modify entry 215", "new entry @ 215".
	reEntryModify = regexp.MustCompile(`(?i)\b(?:entry\s*(?:modify|modified|change|changed|revised|updated?)|(?:modify|modified|change|changed|revised|updated?|new)\s*entry)\b\s*(?:[:=\-–@]|to|at|se)?\s*(?:₹|rs\.?\s*)?(\d+(?:\.\d+)?)`)
	// reLocalCancel drops a call not yet bought: "Avoid", "cancel".
	reLocalCancel = regexp.MustCompile(`(?i)^[^\pL\d]*(avoid|cancel|skip|call cancel|avoid (it|this|karo|kare|kijiye)|skip (it|this|karo|kare))[^\pL\d]*$`)
)

// localSLAt is the stop price of a reLocalSLAt message in paise, 0 if
// none.
func localSLAt(text string) int64 {
	sm := reLocalSLAt.FindStringSubmatch(text)
	if sm == nil {
		return lexSLAt(text)
	}
	return toPaise(sm[1])
}

// reTargetNum is one price in a target list.
var reTargetNum = regexp.MustCompile(`\d+(?:\.\d+)?`)

// localTargets is the targets of a reLocalTargets message in paise: only
// ascending ones above entry. Nil when none qualifies ("Target 2").
func localTargets(text string, entry int64) []int64 {
	sm := reLocalTargets.FindStringSubmatch(text)
	if sm == nil {
		return nil
	}
	var vals []int64
	for _, n := range reTargetNum.FindAllString(sm[1], -1) {
		vals = append(vals, toPaise(n))
	}
	return targetsAbove(vals, entry)
}

// localEntryModify reads "Entry modify 215\nTG 225/250/280": the new
// entry (paise, 0 = none) and the targets of the message's other lines,
// kept above the new entry.
func localEntryModify(text string) (int64, []int64) {
	sm := reEntryModify.FindStringSubmatch(text)
	if sm == nil {
		return 0, nil
	}
	entry := toPaise(sm[1])
	var t []int64
	for _, line := range strings.Split(text, "\n") {
		if reEntryModify.MatchString(line) {
			continue
		}
		if t = localTargets(strings.TrimSpace(line), entry); t != nil {
			break
		}
	}
	return entry, t
}

// targetsAbove keeps the ascending targets above entry.
func targetsAbove(vals []int64, entry int64) []int64 {
	var t []int64
	for _, v := range vals {
		if v > entry && (len(t) == 0 || v > t[len(t)-1]) {
			t = append(t, v)
		}
	}
	return t
}

// inContext handles a message linked to tc. It runs on tc's mailbox.
func (r *router) inContext(tc *tradeCtx, link ctxLink, it *item) {
	h := r.h
	m := it.m
	callID := tc.call.MsgID
	price := pricePost(m.Text)
	switch {
	case isHeading(m.Text):
		r.finish(it, decision{verdict: VerdictNoise, reason: "heading of the next trade, not about a call"}, "")
		return
	case link == linkReply && h.ctxs.canComeBack(tc, it.now) && (saysExit(m.Text) || saysCancel(m.Text)):
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGCancel}, "cancel of a replaced call")
		return
	case link == linkReply && (saysActive(m.Text) || price >= tc.call.TriggerPaise) && h.ctxs.comeBack(tc, it.now):
		// A newer call on its contract replaced this one. The caller's own
		// words or price in its thread bring it back; the LLM's never do.
		h.ctxs.add(tc, m, "activate (replaced call)")
		r.activate(tc, it, "caller confirms the replaced call")
		return
	case link == linkReply && h.ctxs.isClosed(tc):
		h.ctxs.add(tc, m, "call closed")
		d := decision{verdict: VerdictContext, reason: fmt.Sprintf("call %d is closed", callID)}
		if !h.llmOn() || !needsLLM(m.Text, true) || !h.ctxs.canComeBack(tc, it.now) {
			// Nothing in it can be applied: no LLM read is spent on it.
			r.finish(it, d, "")
			return
		}
		// Words on a set-aside call are read at the lowest priority, for
		// the dashboard: the reading is shown and never applied.
		r.read(prioNoise, it, h.ctxs.prompt(tc, link), func(res LLMResult, err error) {
			tc.w.box.push(func() {
				english := r.readDone(it, res, err)
				if err == nil {
					d.reason += fmt.Sprintf("; LLM reads %s %s, not applied: %s", res.Kind, res.Action, res.Reason)
				}
				r.finish(it, d, english)
			})
		})
		return
	case link == linkGuess && saysSafeBook(m.Text):
		r.ambiguousExit(it, "advice to book a small profit, which call is not clear", "")
		return
	case link == linkGuess && !h.llmOn() && exitLike(m.Text, LLMResult{}):
		r.ambiguousExit(it, "no LLM to say which call", "")
		return
	case link == linkGuess && (!h.llmOn() || !needsLLM(m.Text, true)):
		// Several open calls and nothing in the post picks one: no local
		// read acts on a guess, and a post without words is not read.
		log.Printf("[tgsignal] ⚠️ %d:%d unreplied post fits several open calls, not linked: %q", m.ChatID, m.MsgID, clip(m.Text, 80))
		r.finish(it, decision{verdict: VerdictSkipped, reason: "several open calls, post names none of them"}, "")
		return
	case link == linkGuess:
		// Read by the LLM below, shown the other open calls.
	case r.lateLevels(tc, link, it):
		return
	case price > 0 && (link == linkReply || callPrice(tc, price)):
		// A bare price post: in the call's thread, or, posted without a
		// reply, while it is the chat's latest open call and the price is
		// one of its premiums (LIVELONG HARI posts "31😍😍" under a call
		// without replying).
		if h.ctxs.addPrice(tc, m, price) {
			r.activate(tc, it, "caller's price "+rupees(price)+" reached entry "+rupees(tc.call.TriggerPaise))
			return
		}
		r.finish(it, decision{verdict: VerdictContext, reason: "caller's price " + rupees(price), callMsgID: callID}, "")
		return
	case (link == linkReply || link == linkLatest || link == linkScored) && saysActive(m.Text):
		// "Active", "Active 215" (Dec 10 #193218): in the call's thread,
		// or posted without a reply on the chat's only open call or the
		// one call it picks (linkScored: the only call waiting for it).
		if !h.ctxs.claimActivate(tc) {
			h.ctxs.add(tc, m, "active (already confirmed)")
			r.finish(it, decision{verdict: VerdictContext, reason: "Active: call already confirmed or closed", callMsgID: callID}, "")
			return
		}
		h.ctxs.add(tc, m, "activate")
		r.activate(tc, it, "caller says Active")
		return
	case saysSafeBook(m.Text):
		// "Safe trader can book": stratengine sells only when the trade is
		// in profit (Dec 31 TRADEVIX: ignored, then stopped out).
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGSafeBook}, "caller advises to book a small profit")
		return
	case saysWait(m.Text):
		// "Wait for price", in the thread or on the chat's latest open call:
		// not at this price. stratengine makes a call not bought wait for
		// the caller's Active, and sells a trade bought on price that the
		// caller has not confirmed, then waits for the Active (Dec 10
		// LIVELONG HARI #193216: bought at 219.50, stopped, then "Active
		// 215" ran to 318.90).
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGWaitPrice}, "caller says wait for price")
		return
	case saysExit(m.Text) && h.ctxs.isHeld(tc):
		// In the thread or the chat's latest open call: "Exit", "Exit 28-29".
		r.fastExit(tc, it)
		return
	case saysExit(m.Text):
		// The caller is out before our entry: the call must not buy any
		// more (a resting entry order is cancelled by stratengine).
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGCancel}, "caller says exit before our entry: cancel")
		return
	case link == linkReply && h.ctxs.isConfirmed(tc) && saysCTC(m.Text):
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGMoveSL, NewSLPaise: tc.call.TriggerPaise}, "stop to cost")
		return
	case link == linkReply && h.ctxs.isConfirmed(tc) && localSLAt(m.Text) > 0:
		p := localSLAt(m.Text)
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGMoveSL, NewSLPaise: p}, "stop to "+rupees(p))
		return
	case link == linkReply && reEntryModify.MatchString(m.Text):
		entry, t := localEntryModify(m.Text)
		old := tc.call.TriggerPaise
		if !h.ctxs.setEntry(tc, entry) {
			h.ctxs.add(tc, m, "entry modify (call held or closed: ignored)")
			r.finish(it, decision{verdict: VerdictContext, reason: "entry modify " + rupees(entry) + ": call already bought or closed, levels kept", callMsgID: callID}, "")
			return
		}
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGModifyEntry, NewEntryPaise: entry, Targets: t},
			fmt.Sprintf("entry modify %s→%s, targets %v", rupees(old), rupees(entry), t))
		return
	case link == linkReply && localTargets(m.Text, tc.call.TriggerPaise) != nil:
		t := localTargets(m.Text, tc.call.TriggerPaise)
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGSetTargets, Targets: t}, fmt.Sprintf("caller's targets %v", t))
		return
	case link == linkReply && !h.ctxs.isHeld(tc) && saysCancel(m.Text):
		r.localAct(tc, it, model.TGFollowUp{Action: model.TGCancel}, "cancel")
		return
	case saysTargetStep(m.Text):
		// "FIRST TG DONE ✅": one target reached. Our own price ladder
		// sells at T1 and raises the stop; the caller's note never closes
		// the rest (only "all targets done" or an exit does).
		h.ctxs.add(tc, m, "target step")
		r.finish(it, decision{verdict: VerdictContext, reason: "caller's target step: the price ladder handles it", callMsgID: callID}, "")
		return
	case !h.llmOn():
		r.finish(it, r.publish(it, decideRegex(it.rx, it.rxErr)), "")
		return
	case link.unreplied() && !needsLLM(m.Text, true):
		// Unreplied, fewer than 3 letters and no local read (an emoji,
		// a number off the call's premiums): chat.
		r.finish(it, decision{verdict: VerdictSkipped, reason: "no words"}, "")
		return
	case !needsLLM(m.Text, true) && !(link == linkReply && hasActionEmoji(m.Text)):
		// An emoji-only reply ("✅", "❌") is read with the context below.
		h.ctxs.add(tc, m, "none")
		r.finish(it, decision{verdict: VerdictContext, reason: "no words", callMsgID: callID}, "")
		return
	}

	prio := prioConfirm
	if h.ctxs.isHeld(tc) {
		prio = prioExit
	}
	seq := tc.w.nextSeq
	tc.w.nextSeq++
	ctxText := h.ctxs.prompt(tc, link) + h.learn.hint(m.Text)
	r.read(prio, it, ctxText, func(res LLMResult, err error) {
		tc.w.box.push(func() {
			tc.w.apply(seq, func() { r.contextRead(tc, link, it, res, err) })
		})
	})
}

// contextRead applies the LLM's reading of a context message, in message
// order.
func (r *router) contextRead(tc *tradeCtx, link ctxLink, it *item, res LLMResult, err error) {
	h := r.h
	callID := tc.call.MsgID
	english := r.readDone(it, res, err)
	if err == nil {
		h.learn.observe(it.m.Text, res, link, it.m.ChatID, it.now, h.ctxs.stateOf(tc))
	}
	safeBook := err == nil && model.TGFollowUpAction(res.Action) == model.TGSafeBook
	if link == linkGuess && (err != nil || !res.AboutCall || safeBook) && exitLike(it.m.Text, res) {
		why := "the LLM says it is not clearly about the latest call: " + res.Reason
		switch {
		case err != nil:
			why = "the LLM read failed: " + err.Error()
		case safeBook:
			why = "advice to book a small profit, which call is not clear: " + res.Reason
		}
		r.ambiguousExit(it, why, english)
		return
	}
	d := decide(it.rx, it.rxErr, llmWithDefaultSL(res, h.defs), err)
	if err == ErrLLMStale {
		d = decision{verdict: VerdictStale, reason: err.Error()}
	}
	activate := false
	needSL, needTarget := h.chats.needs(it.m.ChatID)
	if f := d.followUp; f != nil {
		switch {
		case link == linkGuess && (needSL || needTarget) && !h.ctxs.isHeld(tc) && (f.Action == model.TGMoveSL || f.Action == model.TGSetTargets):
			// Levels can buy a waiting call here: never on a guess.
			d = decision{verdict: VerdictContext, reason: "levels, but several calls are open and the post names none: " + res.Reason}
		case link.unreplied() && !res.AboutCall:
			d = decision{verdict: VerdictNoise, reason: fmt.Sprintf("not about call %d: %s", callID, res.Reason)}
		case f.Action == model.TGActivate && h.ctxs.isRebuy(tc):
			// Bought and sold once: the LLM's reading alone never buys
			// it again (22 Dec #129605, "Nifty entry").
			d = decision{verdict: VerdictContext, reason: "activate: call already bought once, needs the caller's clear Active: " + res.Reason}
		case f.Action == model.TGActivate && h.ctxs.isHeld(tc):
			// Only the caller's own words or price confirm a held trade.
			d = decision{verdict: VerdictContext, reason: "activate: call already held: " + res.Reason}
		case f.Action == model.TGActivate && !h.ctxs.claimActivate(tc):
			d = decision{verdict: VerdictContext, reason: "activate: call already confirmed, held or closed: " + res.Reason}
		case f.Action == model.TGActivate:
			activate = true
		case f.Action == model.TGSetTargets:
			if f.Targets = targetsAbove(f.Targets, tc.call.TriggerPaise); len(f.Targets) == 0 {
				d = decision{verdict: VerdictContext, reason: "LLM targets not above entry: " + res.Reason}
			}
		case f.Action == model.TGModifyEntry && !h.ctxs.setEntry(tc, f.NewEntryPaise):
			d = decision{verdict: VerdictContext, reason: "entry modify: call already bought or closed, levels kept: " + res.Reason}
		case f.Action == model.TGModifyEntry:
			f.Targets = targetsAbove(f.Targets, f.NewEntryPaise)
		case (f.Action == model.TGExit || f.Action == model.TGSLHit || f.Action == model.TGTargetHit) && !h.ctxs.isHeld(tc):
			// The caller is out before our entry: the call must not buy.
			f.Action = model.TGCancel
			d.reason += "; caller out before our entry: cancel"
		}
		d.callMsgID = callID
	}
	if d.verdict == VerdictNoise && d.callMsgID == 0 && (link == linkReply || res.AboutCall) {
		// Commentary about the call ("Buy 1/2 lots only"): no action, but
		// it belongs to the call's context on the dashboard.
		d.verdict, d.callMsgID = VerdictContext, callID
	}
	read := d.what()
	if read == "" {
		read = "none"
	}
	if d.followUp != nil || link == linkReply || res.AboutCall {
		h.ctxs.add(tc, it.m, read)
	}
	if activate {
		r.activateAs(tc, it, d, english)
		return
	}
	r.finish(it, r.publish(it, d), english)
}

// activate sends the call's confirmation at once, or holds it until the
// LLM has verified the call.
func (r *router) activate(tc *tradeCtx, it *item, why string) {
	// A learned Active is checked by the LLM like a local act.
	_, learned := learnedShapeOf(it.m.Text)
	audit := learned && lexStrict(it.m.Text, lexicon.KindActive) && r.auditBegin()
	r.activateAs(tc, it, confirmed(tc.call.MsgID, why), "")
	if audit {
		r.audit(tc, it, string(model.TGActivate))
	}
}

func (r *router) activateAs(tc *tradeCtx, it *item, d decision, english string) {
	if !r.h.ctxs.isVerified(tc) {
		held := it.m
		held.Received = it.now
		r.h.ctxs.hold(tc, held)
		r.finish(it, decision{verdict: VerdictContext, reason: d.reason + "; held until the LLM checks the call", callMsgID: tc.call.MsgID}, english)
		return
	}
	r.finish(it, r.publish(it, d), english)
}

// sendActivate sends a held confirmation once the call is verified.
func (r *router) sendActivate(tc *tradeCtx, m inMsg, why string) {
	h := r.h
	recv := m.Received
	if recv.IsZero() {
		recv = time.Now()
	}
	f := model.TGFollowUp{ChatID: m.ChatID, MsgID: m.MsgID, ReplyToMsgID: tc.call.MsgID, Action: model.TGActivate,
		ReceivedAt: recv, SentAt: m.Sent, Text: m.Text, ConfirmPricePaise: confirmPrice(m.Text)}
	if err := h.publishFollowUp(f); err != nil {
		log.Printf("[tgsignal] 🚨 publish follow-up %s: %v", f.Key(), err)
		return
	}
	log.Printf("[tgsignal] ↩️ follow-up %s → call %q: activate (%s)", f.Key(), f.CallKey(), why)
	h.noteOutcome(m.ChatID, m.MsgID, "ACTIVATE_SENT: "+why)
}

// fastExit sends the exit of a held call at once; the LLM reads the
// message after, for the log only.
func (r *router) fastExit(tc *tradeCtx, it *item) {
	r.localAct(tc, it, model.TGFollowUp{Action: fastExitAction(it.m.Text)}, "fast exit")
}

// localAct sends a follow-up the code read in a local format at once; the
// LLM reads the message after, for the log only, and a different reading
// is reported as AUDIT_DISAGREE.
func (r *router) localAct(tc *tradeCtx, it *item, f model.TGFollowUp, what string) {
	h := r.h
	d := decision{verdict: VerdictFollowUp, reason: what + " (local, LLM audits)", callMsgID: tc.call.MsgID, followUp: &f}
	h.ctxs.add(tc, it.m, string(f.Action)+" (local)")
	audit := r.auditBegin()
	d = r.publish(it, d)
	r.finish(it, d, "")
	if audit {
		r.audit(tc, it, string(f.Action))
	}
}

// auditBegin counts an audit as busy before its item finishes, so
// waitIdle never returns between the two; false without an LLM.
func (r *router) auditBegin() bool {
	if !r.h.llmOn() {
		return false
	}
	r.add(1)
	return true
}

// audit has the LLM read a message the code acted on locally, for the log;
// a different reading is reported as AUDIT_DISAGREE, and a learned shape
// that read it is demoted. The caller took the busy count (auditBegin).
func (r *router) audit(tc *tradeCtx, it *item, want string) {
	h := r.h
	m := it.m
	_, learned := learnedShapeOf(m.Text)
	h.submit(&llmJob{prio: prioAudit, text: m.Text, ctxText: h.ctxs.prompt(tc, linkReply), deadline: time.Now().Add(5 * time.Minute),
		done: func(res LLMResult, err error) {
			defer r.add(-1)
			if h.status != nil {
				h.status.llmRead(res.Usage.Total, err, time.Now())
			}
			if err != nil {
				return
			}
			if learned {
				h.learn.audit(m.Text, res.Kind == "follow_up" && auditAgrees(want, res.Action), res, time.Now())
			}
			switch {
			case res.Kind == "follow_up" && auditAgrees(want, res.Action):
				h.noteOutcome(m.ChatID, m.MsgID, "AUDIT_OK: LLM reads "+res.Action)
			default:
				line := fmt.Sprintf("%s: LLM reads %s/%s: %s", VerdictAuditDisagree, res.Kind, res.Action, res.Reason)
				log.Printf("[tgsignal] ⚠️ local %s %d:%d %s", want, m.ChatID, m.MsgID, line)
				h.noteOutcome(m.ChatID, m.MsgID, line)
				if h.status != nil {
					h.status.verdict(VerdictAuditDisagree, time.Now())
				}
			}
		}})
}

// read sends one LLM read to the scheduler. The item stays busy until
// done runs.
func (r *router) read(prio llmPrio, it *item, ctxText string, done func(LLMResult, error)) {
	ttl := r.h.maxAge
	if prio >= prioAudit {
		ttl = 5 * time.Minute
	}
	r.h.submit(&llmJob{prio: prio, text: it.m.Text, ctxText: ctxText, deadline: time.Now().Add(ttl), done: done})
}

// readDone records the LLM reading on the entry and status.
func (r *router) readDone(it *item, res LLMResult, err error) string {
	h := r.h
	switch err {
	case ErrLLMStale:
		it.entry.LLM = "stale: " + err.Error()
		return ""
	case ErrLLMDaySaved:
		it.entry.LLM = "skipped: day budget kept for trade reads"
		return ""
	}
	if h.status != nil {
		h.status.llmRead(res.Usage.Total, err, time.Now())
	}
	if err != nil {
		it.entry.LLM = "error: " + err.Error()
		return ""
	}
	it.entry.LLM = res
	log.Printf("[tgsignal] 🗣 %d:%d in English: %q → %s %s (queue %dms, API %dms, %s)", it.m.ChatID, it.m.MsgID, res.English, res.Kind, res.Action, res.QueueMS, res.APIMS, res.Provider)
	return res.English
}

// publish sends d's call or follow-up. A call opens its trade context
// (verified: read by the LLM or with no LLM at all).
func (r *router) publish(it *item, d decision) decision {
	h := r.h
	m := it.m
	switch {
	case d.call != nil:
		if _, _, err := r.publishCall(it, *d.call, true); err != nil {
			d.verdict, d.reason = VerdictError, "publish: "+err.Error()
		}
	case d.followUp != nil:
		f := *d.followUp
		f.ChatID, f.MsgID, f.ReplyToMsgID, f.ReceivedAt, f.Text = m.ChatID, m.MsgID, m.ReplyTo, it.now, m.Text
		f.SentAt = m.Sent
		if f.Action == model.TGActivate && f.ConfirmPricePaise == 0 {
			f.ConfirmPricePaise = confirmPrice(m.Text)
		}
		if d.callMsgID != 0 {
			f.ReplyToMsgID = d.callMsgID // linked through the call's context
		}
		if err := h.publishFollowUp(f); err != nil {
			d.verdict, d.reason = VerdictError, "publish: "+err.Error()
			log.Printf("[tgsignal] 🚨 publish follow-up %s: %v", f.Key(), err)
			break
		}
		log.Printf("[tgsignal] ↩️ follow-up %s → call %q: %s new_sl=%d", f.Key(), f.CallKey(), f.Action, f.NewSLPaise)
	case d.verdict == VerdictDisagree || d.verdict == VerdictRefused || d.verdict == VerdictError:
		log.Printf("[tgsignal] ⚠️ %d:%d %s: %s — %q", m.ChatID, m.MsgID, d.verdict, d.reason, m.Text)
	}
	return d
}

// publishCall publishes a call and opens (or updates) its context.
func (r *router) publishCall(it *item, c model.TGSignal, verified bool) (*tradeCtx, int, error) {
	h := r.h
	m := it.m
	c = withDefaultTargets(c, h.defs)
	c.ChatID, c.MsgID, c.ReceivedAt, c.Text, c.Edited = m.ChatID, m.MsgID, it.now, m.Text, m.Edited
	c.SentAt, c.ReadMS, c.PublishedAt = m.Sent, time.Since(it.start).Milliseconds(), time.Now()
	if err := h.publishCall(c); err != nil {
		log.Printf("[tgsignal] 🚨 publish %s: %v", c.Key(), err)
		return nil, 0, err
	}
	tc, ver := h.ctxs.open(c, verified, it.now)
	for _, id := range it.fragIDs {
		if id != m.MsgID {
			h.ctxs.add(tc, inMsg{ChatID: m.ChatID, MsgID: id, Sent: m.Sent}, "part of the call")
		}
	}
	lo, hi := model.TGRecvLagRange(recvLagMS(m.Sent, it.now))
	log.Printf("[tgsignal] 📨 call %s (%s%s): BUY %s %d%s above %d SL %d (their targets %v) — sent→recv %d–%dms (clock-corrected), read %dms",
		c.Key(), c.Source, editTag(m.Edited), c.Underlying, c.Strike, c.OptionType, c.TriggerPaise, c.SLPaise, c.Targets,
		lo, hi, c.ReadMS)
	return tc, ver, nil
}

// finish logs the message's verdict and ends its work.
func (r *router) finish(it *item, d decision, english string) {
	r.checkEditedFollowUp(it, d)
	it.entry.Verdict, it.entry.Reason = d.verdict, d.reason
	it.entry.ReadMS = time.Since(it.start).Milliseconds()
	r.h.record(it.entry)
	r.h.show(it.entry, english, d)
	r.add(-1)
}

// betterStop gives a regex call armed on a default stop the stop the LLM
// read from the message, when takesStop allows it.
func (r *router) betterStop(it *item, rx model.TGSignal, sl int64) {
	if !r.takesStop(it.m.ChatID, rx, sl) {
		log.Printf("[tgsignal] 🛑 call %d:%d keeps default stop %d (LLM read %d, entry %d)", it.m.ChatID, it.m.MsgID, rx.SLPaise, sl, rx.TriggerPaise)
		return
	}
	f := model.TGFollowUp{ChatID: it.m.ChatID, MsgID: it.m.MsgID, ReplyToMsgID: it.m.MsgID,
		Action: model.TGMoveSL, NewSLPaise: sl, ReceivedAt: it.now, Text: it.m.Text}
	if err := r.h.publishFollowUp(f); err != nil {
		log.Printf("[tgsignal] 🚨 publish LLM stop %s: %v", f.Key(), err)
		return
	}
	log.Printf("[tgsignal] 🛑 call %d:%d takes the LLM's stop %d (default was %d)", it.m.ChatID, it.m.MsgID, sl, rx.SLPaise)
}

// betterTargets is the LLM's targets when the pattern read of the same
// call found none of the caller's (defaults) or fewer, nil otherwise. Only
// ascending targets above the entry count, and with maxR > 0 only those
// within maxR × the call's risk above the entry: a farther one is a
// misread (1400 for 140), and it and every later one are dropped.
func betterTargets(rx model.TGSignal, llm []int64, maxR int64) []int64 {
	var t []int64
	limit := int64(0)
	if risk := rx.TriggerPaise - rx.SLPaise; maxR > 0 && risk > 0 {
		limit = rx.TriggerPaise + maxR*risk
	}
	for _, v := range llm {
		if limit > 0 && v > limit {
			log.Printf("[tgsignal] 🎯 LLM target %d dropped: above %dR (%d) of entry %d", v, maxR, limit, rx.TriggerPaise)
			break
		}
		if v > rx.TriggerPaise && (len(t) == 0 || v > t[len(t)-1]) {
			t = append(t, v)
		}
	}
	if len(t) == 0 {
		return nil
	}
	if !rx.TargetsDefault && len(rx.Targets) >= len(t) {
		return nil
	}
	if slices.Equal(t, rx.Targets) {
		return nil
	}
	return t
}
