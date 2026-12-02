package tgsignal

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

// Miss kinds: what the LLM read that the code (regex or a local format)
// did not. Each one cost an LLM read and its latency; the frequent ones
// are worth a regex rule.
const (
	MissCall     = "call"      // LLM_ONLY: the regex read no call
	MissFollowUp = "follow_up" // a follow-up only the LLM read
	MissTargets  = "targets"   // the regex missed the call's targets
)

// missKind classifies a published reading: "" when the code read it, else
// the miss kind. llmRead says the LLM's reading decided it.
func missKind(verdict, reason string, llmRead bool) string {
	switch {
	case verdict == VerdictSent && strings.HasPrefix(reason, "LLM only"):
		return MissCall
	case verdict == VerdictSent && strings.Contains(reason, "targets from LLM"):
		return MissTargets
	case verdict == VerdictFollowUp && llmRead && !strings.Contains(reason, "(local, LLM audits)"):
		return MissFollowUp
	}
	return ""
}

// Miss is one logged message the code could not read.
type Miss struct {
	ChatID int64
	MsgID  int
	SentAt time.Time
	Text   string
	Kind   string
	LLM    string // the LLM's reading (JSON)
	Reason string
}

// Misses lists the misses logged since since (chat 0 = every chat),
// oldest first, and per chat how many published readings the code made
// (hits) and the LLM made (misses).
func (j *Journal) Misses(since time.Time, chat int64) ([]Miss, map[int64][2]int, error) {
	q := `SELECT chat_id, msg_id, sent_at, text, llm, verdict, reason FROM messages
		WHERE sent_at >= ? AND verdict IN (?, ?)`
	args := []any{since.UTC(), VerdictSent, VerdictFollowUp}
	if chat != 0 {
		q += ` AND chat_id = ?`
		args = append(args, chat)
	}
	rows, err := j.db.Query(q+` ORDER BY sent_at`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []Miss
	counts := map[int64][2]int{}
	for rows.Next() {
		var m Miss
		var verdict string
		if err := rows.Scan(&m.ChatID, &m.MsgID, &m.SentAt, &m.Text, &m.LLM, &verdict, &m.Reason); err != nil {
			return nil, nil, err
		}
		c := counts[m.ChatID]
		m.Kind = missKind(verdict, m.Reason, strings.HasPrefix(m.LLM, "{"))
		if m.Kind == "" {
			c[0]++
		} else {
			c[1]++
			out = append(out, m)
		}
		counts[m.ChatID] = c
	}
	return out, counts, rows.Err()
}

var (
	reShapeNum   = regexp.MustCompile(`\d+(?:[.,]\d+)?`)
	reShapeSpace = regexp.MustCompile(`\s+`)
)

// Shape is a message with its numbers masked, lower case, single spaces:
// messages a caller writes the same way share a shape.
func Shape(text string) string {
	s := reShapeNum.ReplaceAllString(strings.ToLower(text), "#")
	return strings.TrimSpace(reShapeSpace.ReplaceAllString(s, " "))
}

// MissGroup is the misses of one chat, kind and shape.
type MissGroup struct {
	ChatID int64
	Kind   string
	Shape  string
	Count  int
	Last   Miss
}

// GroupMisses groups misses by chat, kind and shape, most frequent first.
func GroupMisses(ms []Miss) []MissGroup {
	type key struct {
		chat        int64
		kind, shape string
	}
	idx := map[key]int{}
	var out []MissGroup
	for _, m := range ms {
		sh := Shape(m.Text)
		k := key{m.ChatID, m.Kind, sh}
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, MissGroup{ChatID: m.ChatID, Kind: m.Kind, Shape: sh})
		}
		out[i].Count++
		out[i].Last = m
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Count > out[b].Count })
	return out
}
