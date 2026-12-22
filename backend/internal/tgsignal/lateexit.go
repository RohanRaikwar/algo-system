package tgsignal

import (
	"fmt"
	"log"
	"time"

	"trading-systemv1/internal/model"
)

// A message older than TG_MAX_AGE (or an edit of a post older than
// maxEditAge) is not acted on. When it says to get out while a call it may
// be about is open, the caller has left a trade we still hold or may still
// buy: it is reported like an ambiguous exit (ambiguous.go), never dropped
// silently. Verdict LATE_EXIT, a note on each of those calls and one
// operator alert; nothing is sold.
//
// One late exit does sell (lateExitSell): an unmistakable one, in the held
// call's own thread, at most TG_LATE_EXIT_MAX after it was posted.

// tooOld logs a message that came too late to act on. show also puts it on
// the dashboard. The journal and dashboard work runs off the Telegram
// update goroutine.
func (r *router) tooOld(m inMsg, entry Entry, now time.Time, show bool) {
	h := r.h
	entry.Verdict = VerdictOld
	late := (exitLike(m.Text, LLMResult{}) || saysCancel(m.Text)) && !h.wasSeen(seenKey(m))
	if late && !h.firstSeen("late#"+seenKey(m), now) {
		return // the other source's copy: reported already
	}
	r.offUpdate(func() {
		if late {
			if ids := r.lateFor(m, now); len(ids) > 0 {
				entry.Verdict = VerdictLateExit
				r.lateExit(m, ids, entry.Reason)
				entry.Reason = fmt.Sprintf("exit came too late (%s), not acted on; open calls: %s", entry.Reason, joinIDs(ids))
				show = true
			}
		}
		h.record(entry)
		if show {
			h.show(entry, "", decision{})
		}
	})
}

// lateFor is the open calls a late exit may be about: the call it replies
// to, else every open call of the chat. None when the message was read
// before (a reaction on an old exit arrives as an edit with the same text,
// and a restart forgets what was seen) or the call replied to is closed.
func (r *router) lateFor(m inMsg, now time.Time) []int {
	h := r.h
	if h.journal != nil {
		known := h.journal.TextOf(m.ChatID, m.MsgID)
		if known == m.Text {
			return nil
		}
		if known == "" && m.Edited && now.Sub(m.Posted) > maxEditAge {
			return nil // an old post never read: the edit may be only a reaction
		}
	}
	if m.ReplyTo != 0 {
		if tc, _ := h.ctxs.link(m, now); tc != nil {
			if h.ctxs.isClosed(tc) {
				return nil
			}
			return []int{tc.call.MsgID}
		}
	}
	return h.ctxs.openIDs(m.ChatID, now)
}

// lateExit reports a late exit on calls ids and to the operator.
func (r *router) lateExit(m inMsg, ids []int, why string) {
	h := r.h
	text, list := clip(m.Text, 80), joinIDs(ids)
	line := fmt.Sprintf("LATE_EXIT: msg %d %q came too late (%s); not acted on, check this trade", m.MsgID, text, why)
	for _, id := range ids {
		h.noteOutcome(m.ChatID, id, line)
	}
	if h.alert != nil {
		h.alert(fmt.Sprintf("Telegram chat %d: exit %q (msg %d) came too late (%s); nothing sold, check open call(s) %s",
			m.ChatID, text, m.MsgID, why, list))
	}
	log.Printf("[tgsignal] ⚠️ %d:%d LATE_EXIT %q (%s), open calls %s", m.ChatID, m.MsgID, text, why, list)
}

// lateExitSell sells on a late exit nobody can mistake: the whole post is
// an exit by the built-in rules (no LLM, no learnt phrase, no edit), it
// replies in the thread of a call we hold, and it was posted at most
// lateExitMax ago. stratengine knows when the trade began and refuses the
// exit when it was posted before that (TGFollowUp.LateUntil). False: not
// such an exit, tooOld reports it.
func (r *router) lateExitSell(m inMsg, entry Entry, now time.Time) bool {
	h := r.h
	age := now.Sub(m.Sent)
	if age > h.lateExitMax || m.Edited || m.ReplyTo == 0 || !saysExit(m.Text) {
		return false
	}
	if _, learned := learnedShapeOf(m.Text); learned {
		return false
	}
	tc, link := h.ctxs.link(m, now)
	if tc == nil || link != linkReply || !h.ctxs.isHeld(tc) {
		return false
	}
	if !h.firstSeen(seenKey(m), now) {
		return true // the other source's copy
	}
	it := r.newItem(m, now, entry)
	r.add(2) // the item, and the notes below
	tc.w.box.push(func() {
		defer r.add(-1)
		if !h.ctxs.isHeld(tc) { // closed meanwhile
			r.finish(it, decision{verdict: VerdictContext, reason: "late exit, call already closed", callMsgID: tc.call.MsgID}, "")
			return
		}
		ago := age.Round(time.Second)
		line := fmt.Sprintf("LATE_EXIT_SENT: msg %d %q posted %s ago, exit sent", m.MsgID, clip(m.Text, 80), ago)
		r.localAct(tc, it, model.TGFollowUp{Action: fastExitAction(m.Text), LateUntil: m.Sent.Add(h.lateExitMax)}, fmt.Sprintf("late exit (%s old)", ago))
		h.noteOutcome(m.ChatID, tc.call.MsgID, line)
		if h.alert != nil {
			h.alert(fmt.Sprintf("Telegram chat %d: exit %q for call %d came %s late; exit sent, check it closed", m.ChatID, clip(m.Text, 80), tc.call.MsgID, ago))
		}
		log.Printf("[tgsignal] ⏰ %d:%d %s", m.ChatID, m.MsgID, line)
	})
	return true
}
