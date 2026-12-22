package tgsignal

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// Journal is the review log: every message read, how it was read, the
// verdict, and what stratengine did with it.
type Journal struct {
	db        *sql.DB
	textReads atomic.Int64 // TextOf calls (tests: hot-path reads)
	// mu orders Record and AddOutcome, so an outcome held in pending is
	// applied by the Record that writes its row, never lost in between.
	mu sync.Mutex
	// pending: outcome lines of messages not journaled yet. A call armed
	// on the regex is published before its LLM check and journaled after
	// it; stratengine's ARMED comes back first (Dec 8-10: 42 of 59 calls
	// lost it).
	pending map[string][]pendingOutcome
}

type pendingOutcome struct {
	line string
	at   time.Time
}

// pendingKept is how long an outcome waits for its message's row.
const pendingKept = 10 * time.Minute

// Verdicts recorded per message.
const (
	VerdictSent     = "SENT"      // call published (Source says how it was read)
	VerdictDisagree = "DISAGREE"  // regex and LLM read different calls: no trade
	VerdictRefused  = "REFUSED"   // a call that cannot be traded (no SL, unsupported, low confidence)
	VerdictFollowUp = "FOLLOW_UP" // follow-up published
	VerdictNoise    = "NOISE"
	VerdictSkipped  = "SKIPPED" // prefilter: price tick / chat, no LLM call
	VerdictOld      = "OLD"     // older than TG_MAX_AGE
	VerdictError    = "ERROR"
	VerdictContext  = "CONTEXT"   // added to a call's trade context, no action
	VerdictMedia    = "MEDIA"     // an image post (read for a split call's contract)
	VerdictStale    = "LLM_STALE" // the LLM read did not start in time (queue full)
	// VerdictAuditDisagree: the LLM read a fast exit as something else
	// (outcome line and status count only; the exit stands).
	VerdictAuditDisagree = "AUDIT_DISAGREE"
	// VerdictAmbiguousExit: an unreplied exit that fits several open calls
	// and was not acted on (no LLM, the LLM said not this call, or failed).
	// Noted on every open call and alerted: a trade may still be open.
	VerdictAmbiguousExit = "AMBIGUOUS_EXIT"
	// VerdictLateExit: an exit or cancel that reached us too late to act on
	// while a call it may be about was open; the operator was alerted.
	VerdictLateExit = "LATE_EXIT"
)

// OpenJournal opens (or creates) the review log.
func OpenJournal(path string) (*Journal, error) {
	db, err := sql.Open("sqlite3", path+"?_journal=WAL&_sync=NORMAL")
	if err != nil {
		return nil, err
	}
	_, err = db.Exec(`
	CREATE TABLE IF NOT EXISTS messages (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		chat_id    INTEGER NOT NULL,
		msg_id     INTEGER NOT NULL,
		reply_to   INTEGER NOT NULL DEFAULT 0,
		edited     INTEGER NOT NULL DEFAULT 0,
		sent_at    DATETIME NOT NULL,
		text       TEXT NOT NULL,
		regex      TEXT NOT NULL DEFAULT '',
		llm        TEXT NOT NULL DEFAULT '',
		verdict    TEXT NOT NULL,
		reason     TEXT NOT NULL DEFAULT '',
		outcome    TEXT NOT NULL DEFAULT '',
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_messages_msg ON messages(chat_id, msg_id);`)
	if err == nil {
		err = addColumns(db, map[string]string{
			"received_at": "DATETIME",
			"read_ms":     "INTEGER NOT NULL DEFAULT 0",
			"link":        "TEXT NOT NULL DEFAULT ''",
		})
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Journal{db: db, pending: map[string][]pendingOutcome{}}, nil
}

// addColumns adds the columns a log made by an older build lacks.
func addColumns(db *sql.DB, cols map[string]string) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info('messages')`)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	rows.Close()
	for name, def := range cols {
		if have[name] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE messages ADD COLUMN ` + name + ` ` + def); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the log.
func (j *Journal) Close() error { return j.db.Close() }

// Entry is one logged message.
type Entry struct {
	ChatID  int64
	MsgID   int
	ReplyTo int
	Edited  bool
	SentAt  time.Time
	Text    string
	Regex   any // parse result or error text
	LLM     any // LLMResult, error text or nil
	Verdict string
	Reason  string
	// Link is how the post was linked to a call's trade context
	// (contexts.linkLabel): "reply", "latest", "scored: …", "guess: …".
	Link string
	// ReceivedAt is when tgsignal got the message; ReadMS how long the
	// regex + LLM read took.
	ReceivedAt time.Time
	ReadMS     int64
}

// Record appends one message's reading.
func (j *Journal) Record(e Entry) error {
	var recv any
	if !e.ReceivedAt.IsZero() {
		recv = e.ReceivedAt.UTC()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	_, err := j.db.Exec(`INSERT INTO messages (chat_id, msg_id, reply_to, edited, sent_at, text, regex, llm, verdict, reason, received_at, read_ms, link)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ChatID, e.MsgID, e.ReplyTo, e.Edited, e.SentAt.UTC(), e.Text, asJSON(e.Regex), asJSON(e.LLM), e.Verdict, e.Reason, recv, e.ReadMS, e.Link)
	if err != nil {
		return err
	}
	// Outcomes that came before this row, in their order.
	k := outcomeKey(e.ChatID, e.MsgID)
	for _, p := range j.pending[k] {
		if _, err := j.appendOutcome(e.ChatID, e.MsgID, p.line); err != nil {
			return err
		}
	}
	delete(j.pending, k)
	return nil
}

// TextOf returns the latest logged text of a message, "" if unknown. Used
// to give the LLM the call a follow-up replies to.
func (j *Journal) TextOf(chatID int64, msgID int) string {
	j.textReads.Add(1)
	var text string
	_ = j.db.QueryRow(`SELECT text FROM messages WHERE chat_id = ? AND msg_id = ? ORDER BY id DESC LIMIT 1`, chatID, msgID).Scan(&text)
	return text
}

// AddOutcome appends stratengine's outcome to the call's latest row.
func (j *Journal) AddOutcome(chatID int64, msgID int, line string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	n, err := j.appendOutcome(chatID, msgID, line)
	if err != nil || n > 0 {
		return err
	}
	// The message is not journaled yet: keep the line for its Record.
	now := time.Now()
	for k, ps := range j.pending {
		if now.Sub(ps[len(ps)-1].at) > pendingKept {
			delete(j.pending, k)
		}
	}
	k := outcomeKey(chatID, msgID)
	j.pending[k] = append(j.pending[k], pendingOutcome{line: line, at: now})
	return nil
}

// appendOutcome adds line to the message's call row (its newest SENT row),
// else its newest row, and reports how many rows it changed. The caller
// holds j.mu.
func (j *Journal) appendOutcome(chatID int64, msgID int, line string) (int64, error) {
	res, err := j.db.Exec(`UPDATE messages SET outcome = CASE WHEN outcome = '' THEN ? ELSE outcome || ' | ' || ? END
		WHERE id = (SELECT id FROM messages WHERE chat_id = ? AND msg_id = ? ORDER BY (verdict = 'SENT') DESC, id DESC LIMIT 1)`,
		line, line, chatID, msgID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func outcomeKey(chatID int64, msgID int) string {
	return strconv.FormatInt(chatID, 10) + ":" + strconv.Itoa(msgID)
}

func asJSON(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case error:
		return x.Error()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(b)
}
