package tgsignal

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/model"
)

// inMsg is one Telegram message, new or edited.
type inMsg struct {
	ChatID  int64
	MsgID   int
	ReplyTo int // message replied to, 0 if none
	Text    string
	Sent    time.Time // send time, or edit time for an edit
	Posted  time.Time // original send time (edits only)
	Edited  bool
	// Version is when this text was written: the edit time when the
	// message has one, also on a copy not delivered as an edit. Zero = Sent.
	Version time.Time
	// Photo is the message's photo, nil if none (read for the fragment
	// join with a call text).
	Photo *photoRef
	// Received is when tgsignal got the message; set on a confirmation
	// held for the LLM check, so its follow-up keeps the arrival time.
	Received time.Time
}

// maxEditAge is how old a message may be for its edit to count: an edit
// to an old call never trades.
const maxEditAge = 30 * time.Minute

// handler turns group messages into calls and follow-ups: allowlisted
// chats only, fresh messages only, each message (or edit) once. With a
// reader, every message that can be an instruction is read by the LLM and
// checked against the regex parser (decide).
type handler struct {
	chats  *chatSet // followed chats (dashboard list; swapped live)
	maxAge time.Duration
	// lateExitMax is how long after it was posted a clear exit in a held
	// call's thread still sells (TG_LATE_EXIT_MAX); 0 = never, alert only.
	lateExitMax time.Duration
	// verifyMax is how long a call or its confirmation waits for the LLM's
	// check (TG_LLM_VERIFY_MAX); 0 = until the LLM answers or gives up.
	verifyMax time.Duration
	// started is when this process started: a message sent before it may
	// have been handled by the one before (alreadyHandled).
	started time.Time
	defs    Defaults // stop and targets for calls that leave them out
	// targetMaxR caps LLM targets at entry + this × risk (0 = no cap).
	targetMaxR int64
	reader     CallReader // nil = regex only
	journal    *Journal   // nil = no review log

	publishCall     func(model.TGSignal) error
	publishFollowUp func(model.TGFollowUp) error
	// prepare tells stratengine which contract a call still being checked
	// is on (model.TGPrepareChannel); it must not block. nil = off.
	prepare func(model.TGSignal)

	status *statusTracker              // nil = not tracked
	sink   func(v model.TGMessageView) // nil = not shown (dashboard list)

	ctxs  *contexts     // each published call's trade context
	sched *llmScheduler // nil = no LLM (regex only)
	// remote sends reads to the llmreader service, and to the two queues
	// above while it is down; nil = always those queues.
	remote *llmRemote
	r      *router
	// frags joins calls split over several posts; nil = off.
	frags *fragments
	// img reads call screenshots; nil = images not read.
	img *imageTools
	// note adds an outcome line to a message on the dashboard; nil = none.
	note func(msgKey, line string)
	// alert tells the operator something needs a look (webhook or log).
	alert func(msg string)
	// learn turns the LLM's reads into lexicon shapes (nil: off).
	learn *learner
	// stage adds the same note as a timeline step; nil = none.
	stage func(msgKey string, st model.TGStage)

	mu         sync.Mutex
	seen       map[string]time.Time // reports made once (firstSeen)
	texts      map[string]*msgTexts // each message's latest text (newText)
	seenPruned time.Time            // last prune of seen
}

func newHandler(cfg Config, reader CallReader, journal *Journal, publishCall func(model.TGSignal) error, publishFollowUp func(model.TGFollowUp) error) *handler {
	h := &handler{
		// Followed chats come only from the dashboard list (loadChannels →
		// applyChannels), never the env: start empty so a stale TG_CHAT_IDS
		// never makes the service follow a channel on its own.
		chats: newChatSet(nil), maxAge: cfg.MaxAge, verifyMax: cfg.LLMVerifyMax, defs: cfg.Defaults(), targetMaxR: cfg.LLMTargetMaxR, reader: reader, journal: journal,
		publishCall: publishCall, publishFollowUp: publishFollowUp, seen: make(map[string]time.Time), texts: make(map[string]*msgTexts), ctxs: newContexts(),
	}
	if cfg.FragmentWindow > 0 {
		h.frags = newFragments(cfg.FragmentWindow)
	}
	h.sched = newMainQueue(cfg)
	if reader != nil { // a fixed reader (tests, tools)
		h.sched.addProvider("reader", reader, llmLimits{})
	}
	h.r = newRouter(h)
	return h
}

// sayNoQuota alerts the operator when no LLM has quota left for a trade
// read (at most once an hour).
func (h *handler) sayNoQuota() {
	h.sched.onNoQuota = noQuotaAlert(h.alert)
}

// submit queues a read at the llmreader service when that is up, else on
// tgsignal's own queue.
func (h *handler) submit(j *llmJob) {
	if h.remote != nil {
		h.remote.submit(j)
		return
	}
	h.sched.submit(j)
}

// llmOn reports whether messages go to the LLM: switched on, and a company
// can be asked here or at the llmreader service. Before our own settings are
// read, the service's companies count.
func (h *handler) llmOn() bool {
	known, on, n := h.sched.state()
	if known && !on {
		return false
	}
	return n > 0 || (h.remote != nil && h.remote.providers() > 0)
}

func noQuotaAlert(alert func(string)) func(time.Duration) {
	return func(wait time.Duration) {
		msg := fmt.Sprintf("Telegram: every LLM is out of quota for %s. Calls go out on the built-in rules only; posts only the LLM can read are not acted on", wait.Round(time.Minute))
		log.Printf("[tgsignal] ⚠️ %s", msg)
		if alert != nil {
			alert(msg)
		}
	}
}

// onMessage handles one message and waits until it and everything it
// started are settled. The service calls router.dispatch, which does not
// wait; tests use this.
func (h *handler) onMessage(_ context.Context, m inMsg, now time.Time) {
	h.r.dispatch(m, now)
	h.r.waitIdle()
}

// replyText is the text of the message m replies to, "" if none.
func (h *handler) replyText(m inMsg) string {
	if m.ReplyTo == 0 || h.journal == nil {
		return ""
	}
	return h.journal.TextOf(m.ChatID, m.ReplyTo)
}

// noteOutcome adds a line to a message's outcome (review log and
// dashboard).
func (h *handler) noteOutcome(chat int64, msgID int, line string) {
	now := time.Now()
	if h.stage != nil {
		h.stage(model.TGMsgKey(chat, msgID), model.TGStage{Event: "NOTE", TS: now, Detail: line})
	}
	line = now.In(time.Local).Format("15:04:05") + " " + line
	if h.journal != nil {
		if err := h.journal.AddOutcome(chat, msgID, line); err != nil {
			log.Printf("[tgsignal] journal outcome: %v", err)
		}
	}
	if h.note != nil {
		h.note(model.TGMsgKey(chat, msgID), line)
	}
}

// show sends the message and its verdict to the dashboard list.
func (h *handler) show(e Entry, english string, d decision) {
	if h.status != nil {
		h.status.verdict(e.Verdict, time.Now())
	}
	if h.sink == nil {
		return
	}
	h.sink(model.TGMessageView{
		ChatID: e.ChatID, MsgID: e.MsgID, ReplyTo: e.ReplyTo, Edited: e.Edited, SentAt: e.SentAt,
		Text: e.Text, English: english, Verdict: e.Verdict, Reason: e.Reason, Summary: d.summary(),
		ReceivedAt: e.ReceivedAt, ReadMS: e.ReadMS, RecvLagMS: recvLagMS(e.SentAt, e.ReceivedAt),
		CallMsgID: d.callMsgID,
	})
}

// summary is a one-line description of what was read.
func (d decision) summary() string {
	s := d.what()
	if d.callMsgID != 0 && s != "" {
		s = fmt.Sprintf("call %d: %s", d.callMsgID, s)
	}
	return s
}

func (d decision) what() string {
	switch {
	case d.call != nil:
		c := d.call
		sl := rupees(c.SLPaise)
		if c.SLDefault {
			sl += " default"
		}
		what := fmt.Sprintf("BUY %s %d%s above %s SL %s", c.Underlying, c.Strike, c.OptionType, rupees(c.TriggerPaise), sl)
		if len(c.Targets) > 0 {
			ts := make([]string, len(c.Targets))
			for i, t := range c.Targets {
				ts[i] = rupees(t)
			}
			what += " TGT " + strings.Join(ts, ",")
			if c.TargetsDefault {
				what += " default"
			}
		}
		return what + " (" + c.Source + ")"
	case d.followUp != nil:
		f := d.followUp
		if f.Action == model.TGMoveSL {
			return "move stop to " + rupees(f.NewSLPaise)
		}
		return string(f.Action)
	}
	return ""
}

// rupees formats paise as "172.00".
func rupees(p int64) string { return fmt.Sprintf("%d.%02d", p/100, p%100) }

// replyToCall reports whether m replies to a message that reads as a call.
func (h *handler) replyToCall(m inMsg) bool {
	if m.ReplyTo == 0 || h.journal == nil {
		return false
	}
	return isCall(h.journal.TextOf(m.ChatID, m.ReplyTo))
}

func (h *handler) record(e Entry) {
	if h.status != nil && (e.Verdict == VerdictSent || e.Verdict == VerdictFollowUp) {
		_, llmRead := e.LLM.(LLMResult)
		h.status.reading(e.ChatID, missKind(e.Verdict, e.Reason, llmRead) != "", time.Now())
	}
	if h.journal == nil {
		return
	}
	if err := h.journal.Record(e); err != nil {
		log.Printf("[tgsignal] journal: %v", err)
	}
}

func editTag(edited bool) string {
	if edited {
		return ", edited"
	}
	return ""
}

// msgTexts is the latest text of one message.
type msgTexts struct {
	hash    uint64
	version time.Time
	// same: every text seen with that version. Telegram's times are whole
	// seconds, so two edits in one second have no order: each counts once.
	same map[uint64]bool
	at   time.Time // when it was last taken
}

func textHash(s string) uint64 {
	f := fnv.New64a()
	f.Write([]byte(s))
	return f.Sum64()
}

func (m inMsg) version() time.Time {
	if m.Version.IsZero() {
		return m.Sent
	}
	return m.Version
}

// newText reports whether m's text is new for its message, and remembers
// it. The same text again is no news: a channel post's reactions arrive as
// edits with the same text, and push and poll each bring a copy, so "Exit
// 28-29" with a ❤️ does not exit twice. A copy older than the latest text
// is dropped too. A caller who edits back to an earlier text (385 → 402 →
// 385) means that text again.
func (h *handler) newText(m inMsg, now time.Time) bool {
	key, hash, v := model.TGMsgKey(m.ChatID, m.MsgID), textHash(m.Text), m.version()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneSeen(now)
	t := h.texts[key]
	switch {
	case t == nil:
		h.texts[key] = &msgTexts{hash: hash, version: v, same: map[uint64]bool{hash: true}, at: now}
		return true
	case hash == t.hash:
		if v.After(t.version) {
			t.version, t.same = v, map[uint64]bool{hash: true}
		}
		t.at = now
		return false
	case v.Before(t.version), v.Equal(t.version) && t.same[hash]:
		return false
	case v.After(t.version):
		t.same = map[uint64]bool{}
	}
	t.hash, t.version, t.at = hash, v, now
	t.same[hash] = true
	return true
}

// isLatestText reports whether m's text is the latest one taken of its
// message, without marking it.
func (h *handler) isLatestText(m inMsg) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.texts[model.TGMsgKey(m.ChatID, m.MsgID)]
	return t != nil && t.hash == textHash(m.Text)
}

// seenKey is a message's identity with its text.
func seenKey(m inMsg) string {
	return fmt.Sprintf("%d:%d#%x", m.ChatID, m.MsgID, textHash(m.Text))
}

// firstSeen reports whether key is new, forgetting keys older than a day.
func (h *handler) firstSeen(key string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, dup := h.seen[key]; dup {
		return false
	}
	h.pruneSeen(now)
	h.seen[key] = now
	return true
}

// pruneSeen forgets keys and texts older than a day, at most once a minute
// (not a full scan per message). The caller holds h.mu.
func (h *handler) pruneSeen(now time.Time) {
	if now.Sub(h.seenPruned) <= time.Minute {
		return
	}
	h.seenPruned = now
	for k, t := range h.seen {
		if now.Sub(t) > 24*time.Hour {
			delete(h.seen, k)
		}
	}
	for k, t := range h.texts {
		if now.Sub(t.at) > 24*time.Hour {
			delete(h.texts, k)
		}
	}
}

// decision is what to do with one message.
type decision struct {
	verdict  string
	reason   string
	call     *model.TGSignal
	followUp *model.TGFollowUp
	// callMsgID is the call a context message is about; its follow-up is
	// sent as a reply to that call.
	callMsgID int
}

func regexView(rx model.TGSignal, err error) any {
	switch {
	case errors.Is(err, ErrNotACall):
		return "not a call"
	case err != nil:
		return "refused: " + err.Error()
	}
	return rx
}

// decideRegex is the regex-only path (LLM switched off or LLM skipped).
func decideRegex(rx model.TGSignal, rxErr error) decision {
	switch {
	case errors.Is(rxErr, ErrNotACall):
		return decision{verdict: VerdictNoise, reason: "regex: not a call"}
	case rxErr != nil:
		return decision{verdict: VerdictRefused, reason: "regex: " + rxErr.Error()}
	}
	rx.Source = "REGEX"
	return decision{verdict: VerdictSent, reason: "regex", call: &rx}
}

// decide combines the regex and LLM readings. The code decides, not the
// model: a text call trades when both readers agree, or on the LLM alone
// only when the regex found no call and the LLM is sure. Any conflict is
// no trade.
func decide(rx model.TGSignal, rxErr error, llm LLMResult, llmErr error) decision {
	if llmErr != nil {
		d := decideRegex(rx, rxErr)
		d.reason = "LLM unavailable (" + llmErr.Error() + "); " + d.reason
		if d.verdict == VerdictNoise {
			d.verdict = VerdictError
		}
		return d
	}
	switch llm.Kind {
	case "new_call":
		lc := llm.Call()
		if rxErr == nil {
			if diff := callDiff(rx, lc); diff != "" {
				return decision{verdict: VerdictDisagree, reason: "regex and LLM differ: " + diff}
			}
			rx.Source = "AGREE"
			rx.ForNextDay = rx.ForNextDay || lc.ForNextDay // LLM's "tomorrow" wins even if regex missed it
			return decision{verdict: VerdictSent, reason: "regex + LLM agree: " + llm.Reason, call: &rx}
		}
		if !supported[lc.Underlying] {
			return decision{verdict: VerdictRefused, reason: fmt.Sprintf("LLM: %q not supported", lc.Underlying)}
		}
		if err := lc.Validate(); err != nil {
			return decision{verdict: VerdictRefused, reason: "LLM call: " + err.Error()}
		}
		if llm.Confidence != "high" {
			return decision{verdict: VerdictRefused, reason: "LLM-only call with " + llm.Confidence + " confidence: " + llm.Reason}
		}
		lc.Source = "LLM_ONLY"
		return decision{verdict: VerdictSent, reason: "LLM only (regex: " + rxErr.Error() + "): " + llm.Reason, call: &lc}
	case "follow_up":
		if rxErr == nil {
			return decision{verdict: VerdictDisagree, reason: "regex read a call, LLM a follow-up: " + llm.Reason}
		}
		f := llm.FollowUp()
		if f.Action == "" || f.Action == "none" {
			// A follow-up that asks for nothing is context, not a refusal.
			return decision{verdict: VerdictContext, reason: "follow-up with no action: " + llm.Reason}
		}
		if err := f.Validate(); err != nil {
			return decision{verdict: VerdictRefused, reason: "follow-up: " + err.Error()}
		}
		return decision{verdict: VerdictFollowUp, reason: llm.Reason, followUp: &f}
	default:
		if rxErr == nil {
			return decision{verdict: VerdictDisagree, reason: "regex read a call, LLM says noise: " + llm.Reason}
		}
		return decision{verdict: VerdictNoise, reason: llm.Reason}
	}
}

// callDiff names the fields two readings disagree on, "" if none.
func callDiff(a, b model.TGSignal) string {
	var out string
	add := func(name string, x, y any) {
		if x != y {
			out += fmt.Sprintf("%s %v≠%v ", name, x, y)
		}
	}
	add("underlying", a.Underlying, b.Underlying)
	add("strike", a.Strike, b.Strike)
	add("type", a.OptionType, b.OptionType)
	add("entry", a.TriggerPaise, b.TriggerPaise)
	// A default stop is not a reading: only two stops read from the
	// message can disagree.
	if !a.SLDefault && !b.SLDefault {
		add("sl", a.SLPaise, b.SLPaise)
	}
	return out
}

// confirmed is the activate follow-up for a call its caller confirmed.
func confirmed(callMsgID int, why string) decision {
	return decision{verdict: VerdictFollowUp, reason: why, callMsgID: callMsgID, followUp: &model.TGFollowUp{Action: model.TGActivate}}
}
