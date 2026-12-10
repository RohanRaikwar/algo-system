package tgsignal

import (
	"encoding/json"
	"sort"
	"time"

	"trading-systemv1/internal/tgsignal/lexicon"
)

// Lexicon coverage: how much of the journal the lexicon reads, so a
// missing word shows up in a report, not in a lost trade
// (cmd/tools/tglexicon).

// LexRow is one journal message for the coverage report.
type LexRow struct {
	ChatID  int64
	MsgID   int
	ReplyTo int
	SentAt  time.Time
	Text    string
	LLM     string // the LLM's reading (JSON), "" if none
	Verdict string
	Link    string // how it was linked to a call (Entry.Link)
}

// LexRows lists the messages logged since since (chat 0 = every chat).
func (j *Journal) LexRows(since time.Time, chat int64) ([]LexRow, error) {
	q := `SELECT chat_id, msg_id, reply_to, sent_at, text, llm, verdict, link FROM messages WHERE sent_at >= ?`
	args := []any{since.UTC()}
	if chat != 0 {
		q += ` AND chat_id = ?`
		args = append(args, chat)
	}
	rows, err := j.db.Query(q+` ORDER BY sent_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LexRow
	for rows.Next() {
		var r LexRow
		if err := rows.Scan(&r.ChatID, &r.MsgID, &r.ReplyTo, &r.SentAt, &r.Text, &r.LLM, &r.Verdict, &r.Link); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LexMiss is a message shape the LLM read as an action and the lexicon
// found no intent in: the next lexicon row.
type LexMiss struct {
	ChatID int64
	Action string
	Shape  string
	Count  int
	Text   string // the latest one
}

// LexDisagree is a message the lexicon read strictly as one instruction
// and the LLM read as another: a wrong row or a missing negation.
type LexDisagree struct {
	ChatID  int64
	MsgID   int
	Text    string
	Lexicon string // strict kind
	LLM     string // LLM action
}

// WordCount is an uncovered word and how often trade posts used it.
type WordCount struct {
	Word  string
	Count int
}

// LexReport is the coverage of a journal.
type LexReport struct {
	Missed   []LexMiss     // most frequent first
	Disagree []LexDisagree // in time order
	Unknown  []WordCount   // most frequent first
	// Rate per chat: trade posts with at least one intent, of all trade
	// posts (replies, follow-ups, context).
	Rate map[int64][2]int
}

// lexAction is the follow-up action a strict lexicon kind stands for, ""
// for kinds that never act.
var lexAction = map[string]string{
	lexicon.KindExit: "exit", lexicon.KindSLHit: "sl_hit", lexicon.KindAllTargets: "target_hit",
	lexicon.KindActive: "activate", lexicon.KindWait: "wait_price", lexicon.KindCTC: "move_sl",
	lexicon.KindSLMove: "move_sl", lexicon.KindCancel: "cancel", lexicon.KindSetTargets: "set_targets",
	lexicon.KindEntryModify: "modify_entry",
}

// LexCoverage reads every row with the lexicon and compares it with the
// LLM's reading.
func LexCoverage(rows []LexRow) LexReport {
	rep := LexReport{Rate: map[int64][2]int{}}
	type key struct {
		chat          int64
		action, shape string
	}
	missIdx := map[key]int{}
	words := map[string]int{}
	for _, row := range rows {
		rd := lexicon.Read(row.Text)
		var llm LLMResult
		if row.LLM != "" {
			_ = json.Unmarshal([]byte(row.LLM), &llm)
		}
		action := llm.Action
		if action == "none" {
			action = ""
		}
		trade := row.ReplyTo != 0 || row.Verdict == VerdictFollowUp || row.Verdict == VerdictContext || row.Verdict == VerdictAuditDisagree
		if trade {
			n := rep.Rate[row.ChatID]
			n[1]++
			if rd.Any() {
				n[0]++
			}
			rep.Rate[row.ChatID] = n
			for _, w := range rd.Unknown {
				words[w]++
			}
		}
		if action != "" && llm.Kind == "follow_up" && !rd.Any() {
			k := key{row.ChatID, action, Shape(row.Text)}
			if i, ok := missIdx[k]; ok {
				rep.Missed[i].Count++
				rep.Missed[i].Text = row.Text
			} else {
				missIdx[k] = len(rep.Missed)
				rep.Missed = append(rep.Missed, LexMiss{ChatID: row.ChatID, Action: action, Shape: k.shape, Count: 1, Text: row.Text})
			}
		}
		if k := rd.StrictKind(); k != "" && action != "" && !auditAgrees(lexAction[k], action) {
			rep.Disagree = append(rep.Disagree, LexDisagree{ChatID: row.ChatID, MsgID: row.MsgID, Text: row.Text, Lexicon: k, LLM: action})
		}
	}
	sort.SliceStable(rep.Missed, func(a, b int) bool { return rep.Missed[a].Count > rep.Missed[b].Count })
	for w, n := range words {
		rep.Unknown = append(rep.Unknown, WordCount{w, n})
	}
	sort.Slice(rep.Unknown, func(a, b int) bool {
		if rep.Unknown[a].Count != rep.Unknown[b].Count {
			return rep.Unknown[a].Count > rep.Unknown[b].Count
		}
		return rep.Unknown[a].Word < rep.Unknown[b].Word
	})
	return rep
}
