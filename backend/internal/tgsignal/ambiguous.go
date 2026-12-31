package tgsignal

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"trading-systemv1/config"
	"trading-systemv1/internal/notification"
	"trading-systemv1/internal/tgsignal/lexicon"
)

// An unreplied exit ("Sl Hit", "Exit") that fits several open calls is
// never sold on a guess: a missed exit still has the exchange stop, a
// wrong one closes the wrong trade. When nothing acts on it (no LLM, the
// LLM says it is not clearly about the latest call, or the read fails) it
// is reported, never dropped silently: verdict AMBIGUOUS_EXIT in the
// journal and the dashboard, a note on every open call's timeline, and one
// operator alert.

// exitLike reports whether a post says to get out (not negated): the
// lexicon reads an exit, SL hit or all targets, the regex says exit, or
// the LLM read an exit.
func exitLike(text string, res LLMResult) bool {
	r := lexicon.Read(text)
	if r.Has(lexicon.KindExit) || r.Has(lexicon.KindSLHit) || r.Has(lexicon.KindAllTargets) || saysExit(text) || saysSafeBook(text) {
		return true
	}
	switch res.Action {
	case "exit", "sl_hit", "target_hit", "safe_book":
		return true
	}
	return false
}

// ambiguousExit reports an unreplied exit that fits several open calls and
// was not acted on.
func (r *router) ambiguousExit(it *item, why, english string) {
	h := r.h
	m := it.m
	ids := h.ctxs.openIDs(m.ChatID, it.now)
	list := joinIDs(ids)
	text := clip(m.Text, 80)
	line := fmt.Sprintf("AMBIGUOUS_EXIT: msg %d %q fits %d open calls (%s); not acted on, check this trade", m.MsgID, text, len(ids), list)
	for _, id := range ids {
		h.noteOutcome(m.ChatID, id, line)
	}
	if h.alert != nil {
		h.alert(fmt.Sprintf("Telegram chat %d: unreplied exit %q (msg %d) fits %d open calls (%s); nothing sold, check the trade (%s)",
			m.ChatID, text, m.MsgID, len(ids), list, why))
	}
	log.Printf("[tgsignal] ⚠️ %d:%d AMBIGUOUS_EXIT %q fits %d open calls (%s): %s", m.ChatID, m.MsgID, text, len(ids), list, why)
	r.finish(it, decision{verdict: VerdictAmbiguousExit, reason: fmt.Sprintf("exit fits %d open calls (%s), not acted on: %s", len(ids), list, why)}, english)
}

// openIDs are the message ids of chat's open calls, oldest first (as
// linkFull counts them: not closed, not past their arm window).
func (cs *contexts) openIDs(chat int64, now time.Time) []int {
	_, _, _, ids := cs.linkFull(inMsg{ChatID: chat}, now)
	return ids
}

func joinIDs(ids []int) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.Itoa(id)
	}
	return strings.Join(s, ", ")
}

// operatorAlert sends msg to TG_NOTIFY_WEBHOOK, else STRAT_NOTIFY_WEBHOOK
// (the webhook stratengine alerts on), else the log; off the caller's
// goroutine with a timeout.
func operatorAlert() func(msg string) {
	var n notification.Notifier = notification.NewLogNotifier()
	if url := config.GetEnv("TG_NOTIFY_WEBHOOK", config.GetEnv("STRAT_NOTIFY_WEBHOOK", "")); url != "" {
		n = notification.NewWebhookNotifier(url)
	}
	return func(msg string) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := n.Send(ctx, notification.Alert{Level: notification.AlertCritical, Title: "Telegram: exit not acted on", Message: msg}); err != nil {
				log.Printf("[tgsignal] alert: %v", err)
			}
		}()
	}
}
