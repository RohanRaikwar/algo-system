package tgsignal

import (
	"fmt"
	"regexp"
	"strings"

	"trading-systemv1/internal/model"
)

// A channel can require the caller's own stop and/or target (chatSet.needs).
// stratengine keeps a call without them waiting; here the caller's late
// levels are read and sent on.

// reLevelFiller is what may stand beside the levels in a post that only
// gives levels.
var reLevelFiller = regexp.MustCompile(`\b(?:NEW|UPDATED?|REVISED|FOR|THIS|AND|IS|AT|PRICE|RS|POINTS?|PTS?)\b`)

// localLevels reads a post that only gives a call's levels: "SL 190",
// "TGT 240/260", or both. The stop must be below entry and the targets
// ascending above it, else nothing is read.
func localLevels(text string, entry int64) (sl int64, targets []int64) {
	up := normalizeUnderlying(text)
	if strings.Contains(up, "?") || hasActionEmoji(text) {
		return 0, nil
	}
	rest := up
	for _, re := range []*regexp.Regexp{reSL, reTarget, reOrdinal, reNumber, reLevelFiller} {
		rest = re.ReplaceAllString(rest, " ")
	}
	if reAnyLetter.MatchString(rest) {
		return 0, nil
	}
	hasSL, hasTarget := reSL.MatchString(up), reTarget.MatchString(up)
	if hasSL {
		if m := reSLPoints.FindStringSubmatch(up); m != nil {
			sl = entry - toPaise(m[1])
		} else if n := numbersAfter(up, reSL); len(n) == 1 {
			sl = n[0]
		}
		if sl <= 0 || sl >= entry {
			return 0, nil
		}
	}
	if hasTarget {
		var all []int64
		if m := reTargetN.FindAllStringSubmatch(up, -1); len(m) > 0 {
			for _, t := range m {
				all = append(all, toPaise(t[1]))
			}
		} else {
			all = numbersAfter(up, reTarget)
		}
		targets = targetsAbove(all, entry)
		if len(targets) == 0 || len(targets) != len(all) {
			return 0, nil
		}
	}
	return sl, targets
}

var reAnyLetter = regexp.MustCompile(`\pL`)

// lateLevels sends the levels of a post on a waiting call whose channel
// needs them: a reply, or the chat's only open call. Both levels of one post
// are sent, the needed one last, so a call that then buys has them both.
func (r *router) lateLevels(tc *tradeCtx, link ctxLink, it *item) bool {
	h := r.h
	needSL, needTarget := h.chats.needs(it.m.ChatID)
	if !needSL && !needTarget || link != linkReply && link != linkLatest || h.ctxs.isHeld(tc) || h.ctxs.isClosed(tc) {
		return false
	}
	sl, targets := localLevels(it.m.Text, tc.call.TriggerPaise)
	if sl == 0 && targets == nil {
		return false
	}
	var acts []model.TGFollowUp
	if targets != nil {
		acts = append(acts, model.TGFollowUp{Action: model.TGSetTargets, Targets: targets})
	}
	if sl > 0 {
		f := model.TGFollowUp{Action: model.TGMoveSL, NewSLPaise: sl}
		if needSL {
			acts = append(acts, f)
		} else {
			acts = append([]model.TGFollowUp{f}, acts...)
		}
	}
	for _, f := range acts[:len(acts)-1] {
		r.publish(it, decision{callMsgID: tc.call.MsgID, followUp: &f})
	}
	r.localAct(tc, it, acts[len(acts)-1], fmt.Sprintf("caller's levels: stop %s, targets %v", rupees(sl), targets))
	return true
}

// takesStop reports whether the LLM's stop sl replaces the default stop of
// rx: below the entry, and above our default, except on a channel that
// needs the caller's stop, where the default is only a placeholder.
func (r *router) takesStop(chat int64, rx model.TGSignal, sl int64) bool {
	needSL, _ := r.h.chats.needs(chat)
	return sl > 0 && sl < rx.TriggerPaise && (needSL || sl > rx.SLPaise)
}

// callerTargets is betterTargets; on a channel that needs the caller's
// targets, also ones equal to our defaults count as given.
func (r *router) callerTargets(chat int64, rx model.TGSignal, llm []int64) []int64 {
	if _, needTarget := r.h.chats.needs(chat); needTarget && rx.TargetsDefault {
		rx.Targets = nil
	}
	return betterTargets(rx, llm, r.h.targetMaxR)
}

// givesLevels reports an edit that gives a level the call lacked and its
// channel needs. sameCall does not compare default levels.
func (r *router) givesLevels(old, edit model.TGSignal) bool {
	needSL, needTarget := r.h.chats.needs(old.ChatID)
	return needSL && old.SLDefault && !edit.SLDefault && edit.SLPaise > 0 ||
		needTarget && old.TargetsDefault && !edit.TargetsDefault && len(edit.Targets) > 0
}
