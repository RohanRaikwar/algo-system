package tgsignal

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"trading-systemv1/internal/model"
)

// Attribution replay (cmd/tools/tglinkreplay): rebuild each chat's open
// calls from a journal, published calls plus their timed outcome events,
// and link every unreplied post with the current rules (contexts.link),
// against the older rule "the chat's latest open call".

// LinkChange is an unreplied post the current rules link differently.
type LinkChange struct {
	ChatID int64
	MsgID  int
	SentAt time.Time
	Text   string
	Old    int    // call the older rule picked (latest open)
	New    int    // call the current rules pick
	Label  string // contexts.linkLabel
}

// LinkReplay is the replay of one or more journals.
type LinkReplay struct {
	Posts   int            // unreplied posts with at least one open call
	Kinds   map[string]int // latest, scored, guess
	Changed []LinkChange   // scored onto another call than the latest
	Guesses []LinkChange   // several open calls, nothing picks one: now waits for the LLM
}

type timedEvent struct {
	at     time.Time
	call   int
	event  string
	detail string
}

// ReplayLinks replays every chat's posts sent since since (chat 0 = every
// chat). loc is the zone of the outcome times (the server's, IST).
func (j *Journal) ReplayLinks(since time.Time, chat int64, defs Defaults, loc *time.Location) (LinkReplay, error) {
	rep := LinkReplay{Kinds: map[string]int{}}
	chats := []int64{chat}
	if chat == 0 {
		var err error
		if chats, err = j.chats(); err != nil {
			return rep, err
		}
	}
	for _, c := range chats {
		rows, err := j.since(c, since)
		if err != nil {
			return rep, err
		}
		replayChat(&rep, c, rows, defs, loc)
	}
	return rep, nil
}

func replayChat(rep *LinkReplay, chat int64, rows []journalRow, defs Defaults, loc *time.Location) {
	walkChat(chat, rows, defs, loc, func(cs *contexts, r journalRow) {
		if r.replyTo != 0 || strings.TrimSpace(r.text) == "" {
			return
		}
		m := inMsg{ChatID: chat, MsgID: r.msgID, Text: r.text, Sent: r.sent}
		old := latestOpen(cs, chat)
		if old == nil {
			return
		}
		tc, l, label := cs.linkLabel(m, r.sent)
		if tc == nil {
			return
		}
		rep.Posts++
		kind, _, _ := strings.Cut(label, ":")
		rep.Kinds[kind]++
		ch := LinkChange{ChatID: chat, MsgID: r.msgID, SentAt: r.sent, Text: r.text, Old: old.call.MsgID, New: tc.call.MsgID, Label: label}
		switch {
		case l == linkGuess:
			rep.Guesses = append(rep.Guesses, ch)
		case ch.Old != ch.New:
			rep.Changed = append(rep.Changed, ch)
		}
	})
}

// walkChat rebuilds a chat's trade contexts from its journal rows in
// order (each SENT row opens its call, its timed outcome events apply when
// their time comes) and calls post with every other row, once per text,
// after the events before it.
func walkChat(chat int64, rows []journalRow, defs Defaults, loc *time.Location, post func(cs *contexts, r journalRow)) {
	cs := newContexts()
	var pending []timedEvent
	seen := map[string]bool{} // a message logged again with the same text (reactions, re-reads)
	for _, r := range rows {
		if k := strconv.Itoa(r.msgID) + "\x00" + r.text; seen[k] {
			continue
		} else {
			seen[k] = true
		}
		// Apply every outcome event that happened before this post.
		sort.SliceStable(pending, func(a, b int) bool { return pending[a].at.Before(pending[b].at) })
		k := 0
		for k < len(pending) && !pending[k].at.After(r.sent) {
			ev := pending[k]
			cs.outcomeDetail(model.TGMsgKey(chat, ev.call), ev.event, ev.detail, ev.at)
			k++
		}
		pending = pending[k:]

		if r.verdict == VerdictSent {
			c, ok := r.call(chat, defs)
			if !ok {
				continue
			}
			cs.open(c, true, r.sent)
			pending = append(pending, timedOutcome(r.outcome, r.msgID, r.sent, loc)...)
			continue
		}
		post(cs, r)
	}
}

// latestOpen is the chat's open call posted last (the older rule).
func latestOpen(cs *contexts, chat int64) *tradeCtx {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	var latest *tradeCtx
	for _, tc := range cs.byChat[chat] {
		if !tc.closed && (latest == nil || tc.call.MsgID > latest.call.MsgID) {
			latest = tc
		}
	}
	return latest
}

// timedOutcome are the events of a call's outcome column ("09:31:00
// ENTERED +1ms: …"), timed on the call's day in loc.
func timedOutcome(outcome string, call int, sent time.Time, loc *time.Location) []timedEvent {
	day := sent.In(loc)
	var out []timedEvent
	for _, line := range strings.Split(outcome, " | ") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		hms, err := time.ParseInLocation("15:04:05", f[0], loc)
		if err != nil {
			continue
		}
		at := time.Date(day.Year(), day.Month(), day.Day(), hms.Hour(), hms.Minute(), hms.Second(), 0, loc)
		if at.Before(sent.Add(-time.Second)) {
			at = at.AddDate(0, 0, 1) // past midnight
		}
		out = append(out, timedEvent{at: at, call: call, event: strings.TrimSuffix(f[1], ":"), detail: line})
	}
	return out
}

// chats are the chats in the journal.
func (j *Journal) chats() ([]int64, error) {
	rows, err := j.db.Query(`SELECT DISTINCT chat_id FROM messages`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var c int64
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
