package tgsignal

import (
	"fmt"
	"log"
	"time"
)

// A message older than TG_MAX_AGE (or an edit of a post older than
// maxEditAge) is not acted on. When it says to get out while a call it may
// be about is open, the caller has left a trade we still hold or may still
// buy: it is reported like an ambiguous exit (ambiguous.go), never dropped
// silently. Verdict LATE_EXIT, a note on each of those calls and one
// operator alert; nothing is sold.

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
