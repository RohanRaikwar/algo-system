package tgsignal

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/tgsignal/lexicon"
)

// The learner turns the LLM's reads into lexicon shapes. Every confident
// LLM read of a short post linked to one call (reply, latest, scored;
// never a guess) is evidence for the post's shape (lexicon.Shape: its
// canonical words, numbers as "#"). A shape the LLM read as the same
// action at least minAgree times on minDays IST days with no other
// reading is promoted: the lexicon reads it strict (confidence
// "learned") and it acts locally like a lexicon.tsv row. Every local act
// of a learned shape is audited by the LLM; one disagreement, from an
// audit or a later read, demotes it for good (rejected, alerted).

// Shape states.
const (
	shapeCandidate = "candidate"
	shapeLearned   = "learned"
	shapeRejected  = "rejected"
)

// learnKinds are the kinds a shape may be promoted to: the ones that act
// through a local read.
var learnKinds = map[string]bool{lexicon.KindExit: true, lexicon.KindSLHit: true, lexicon.KindAllTargets: true,
	lexicon.KindActive: true, lexicon.KindWait: true, lexicon.KindCTC: true, lexicon.KindCancel: true}

// learnShape is one shape's evidence, stored as JSON in Redis.
type learnShape = model.TGLexShape

type learner struct {
	mu       sync.Mutex
	shapes   map[string]*learnShape
	minAgree int
	minDays  int
	loc      *time.Location
	save     func(learnShape) // persist one shape (off the hot path)
	alert    func(string)
	// setLexicon installs the learned shapes (lexicon.SetLearned; a
	// replay keeps the live lexicon as it is).
	setLexicon func([]lexicon.Learned) []string
}

func newLearner(minAgree, minDays int, loc *time.Location) *learner {
	return &learner{shapes: map[string]*learnShape{}, minAgree: minAgree, minDays: minDays, loc: loc, setLexicon: lexicon.SetLearned}
}

// LearnReplay replays journals through a learner: each day's calls and
// their outcome events are rebuilt (as tglinkreplay does), every LLM read
// of a post is linked to its call and observed with that call's state. The
// live lexicon is not changed.
type LearnReplay struct{ l *learner }

// NewLearnReplay is a replay with the given thresholds.
func NewLearnReplay(minAgree, minDays int) *LearnReplay {
	l := newLearner(minAgree, minDays, istLoc())
	l.setLexicon = func([]lexicon.Learned) []string { return nil }
	return &LearnReplay{l: l}
}

// Feed replays one journal (feed days in order).
func (rp *LearnReplay) Feed(j *Journal, since time.Time, defs Defaults) error {
	chats, err := j.chats()
	if err != nil {
		return err
	}
	for _, chat := range chats {
		rows, err := j.since(chat, since)
		if err != nil {
			return err
		}
		walkChat(chat, rows, defs, istLoc(), func(cs *contexts, r journalRow) {
			if r.llm == "" || strings.TrimSpace(r.text) == "" {
				return
			}
			var res LLMResult
			if json.Unmarshal([]byte(r.llm), &res) != nil {
				return
			}
			m := inMsg{ChatID: chat, MsgID: r.msgID, ReplyTo: r.replyTo, Text: r.text, Sent: r.sent}
			tc, link := cs.link(m, r.sent)
			if tc == nil {
				return
			}
			rp.l.observe(r.text, res, link, chat, r.sent, cs.stateOf(tc))
		})
	}
	return nil
}

// Shapes is what the learner holds, most read first.
func (rp *LearnReplay) Shapes() []learnShape {
	out := make([]learnShape, 0, len(rp.l.shapes))
	for _, s := range rp.l.shapes {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Agree != out[j].Agree {
			return out[i].Agree > out[j].Agree
		}
		return out[i].Shape < out[j].Shape
	})
	return out
}

func istLoc() *time.Location { return time.FixedZone("IST", 5*3600+1800) }

// kindOfAction is the learnable lexicon kind an LLM follow-up action
// stands for, "" for none.
func kindOfAction(action string) string {
	for k, a := range lexAction {
		if a == action && learnKinds[k] && k != lexicon.KindSLMove {
			return k
		}
	}
	return ""
}

// callState is the state of the call a read post was linked to.
type callState int

const (
	callUnknown   callState = iota // replay: the state is not known
	callWaiting                    // not bought, not confirmed
	callConfirmed                  // the caller's Active came, not bought yet
	callHeld                       // bought
	callClosed                     // exited, dropped or cancelled
)

// stateFits reports whether the call's state lets the action of kind
// apply, so an LLM "no" is about the words, not the trade: no Active for
// a call already confirmed or held, no cancel of a held call, no
// cost-to-cost before the buy, nothing on a closed call.
func stateFits(kind string, st callState) bool {
	switch {
	case st == callUnknown:
		return true
	case st == callClosed:
		return false
	case kind == lexicon.KindActive:
		return st == callWaiting
	case kind == lexicon.KindCancel:
		return st != callHeld
	case kind == lexicon.KindCTC:
		return st == callHeld
	}
	return true
}

// stateOf is tc's state for the learner.
func (cs *contexts) stateOf(tc *tradeCtx) callState {
	switch {
	case cs.isClosed(tc):
		return callClosed
	case cs.isHeld(tc):
		return callHeld
	case cs.isConfirmed(tc):
		return callConfirmed
	}
	return callWaiting
}

// observe records one LLM read of text, a post linked to a call in state
// st. A read that differs from the shape's kind counts against it only
// when st lets that kind apply.
func (l *learner) observe(text string, res LLMResult, link ctxLink, chat int64, now time.Time, st callState) {
	if l == nil || res.Confidence != "high" || (link != linkReply && link != linkLatest && link != linkScored) {
		return
	}
	shape, ok := lexicon.Shape(text)
	if !ok {
		return
	}
	kind := ""
	if res.Kind == "follow_up" && res.AboutCall {
		kind = kindOfAction(res.Action)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.shapes[shape]
	if s == nil {
		if kind == "" || conflicts(text, kind) {
			return
		}
		s = &learnShape{Shape: shape, Kind: kind, State: shapeCandidate}
		l.shapes[shape] = s
	}
	switch {
	case kind == s.Kind:
		l.agree(s, text, chat, now)
	case !stateFits(s.Kind, st):
		// The trade, not the wording, made the LLM say no.
	default:
		l.disagree(s, fmt.Sprintf("LLM read %q as %s/%s: %s", clip(text, 60), res.Kind, res.Action, res.Reason), now)
	}
}

// audit records the LLM's audit of a local act on text.
func (l *learner) audit(text string, agrees bool, res LLMResult, now time.Time) {
	if l == nil {
		return
	}
	shape, ok := learnedShapeOf(text)
	if !ok {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.shapes[shape]
	if s == nil {
		return
	}
	if agrees {
		s.Agree++
		s.Updated = now
		l.persist(s)
		return
	}
	l.disagree(s, fmt.Sprintf("LLM audit read %q as %s/%s: %s", clip(text, 60), res.Kind, res.Action, res.Reason), now)
}

// learnedShapeOf is the learned phrase that read text, if any.
func learnedShapeOf(text string) (string, bool) {
	for _, in := range lexicon.Read(text).Intents {
		if in.Learned {
			return in.Phrase, true
		}
	}
	return "", false
}

// conflicts reports a post that already says another kind ("hold" in it
// while the LLM read an exit): never learned.
func conflicts(text, kind string) bool {
	for _, in := range lexicon.Read(text).Intents {
		if in.Kind != kind && in.Kind != lexicon.KindResult && in.Kind != lexicon.KindPromo && in.Kind != lexicon.KindNextDay {
			return true
		}
	}
	return false
}

func (l *learner) agree(s *learnShape, text string, chat int64, now time.Time) {
	s.Agree++
	s.Updated = now
	if d := now.In(l.loc).Format("2006-01-02"); !slices.Contains(s.Days, d) {
		s.Days = append(s.Days, d)
		if len(s.Days) > 10 {
			s.Days = s.Days[1:]
		}
	}
	if !slices.Contains(s.Chats, chat) {
		s.Chats = append(s.Chats, chat)
	}
	s.Texts = append(s.Texts, clip(text, 80))
	if len(s.Texts) > 3 {
		s.Texts = s.Texts[1:]
	}
	if s.State == shapeCandidate && s.Disagree == 0 && s.Agree >= l.minAgree && len(s.Days) >= l.minDays {
		s.State = shapeLearned
		log.Printf("[tgsignal] 🎓 learned %q as %s (%d LLM reads on %d days)", s.Shape, s.Kind, s.Agree, len(s.Days))
		l.useLearned()
	}
	l.persist(s)
}

func (l *learner) disagree(s *learnShape, why string, now time.Time) {
	s.Disagree++
	s.Updated = now
	if s.State == shapeLearned {
		s.State, s.Why = shapeRejected, why
		l.useLearned()
		msg := fmt.Sprintf("learned phrase %q (%s) demoted: %s", s.Shape, s.Kind, why)
		log.Printf("[tgsignal] ⚠️ %s", msg)
		if l.alert != nil {
			l.alert(msg)
		}
	} else if s.State == shapeCandidate {
		s.State, s.Why = shapeRejected, why
	}
	l.persist(s)
}

// useLearned makes the lexicon read the learned shapes. The caller holds mu.
func (l *learner) useLearned() {
	var rows []lexicon.Learned
	for _, s := range l.shapes {
		if s.State == shapeLearned {
			rows = append(rows, lexicon.Learned{Shape: s.Shape, Kind: s.Kind})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Shape < rows[j].Shape })
	for _, sk := range l.setLexicon(rows) {
		log.Printf("[tgsignal] learned shape skipped: %s", sk)
	}
}

func (l *learner) persist(s *learnShape) {
	if l.save != nil {
		l.save(*s)
	}
}

// load restores saved shapes.
func (l *learner) load(shapes []learnShape) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range shapes {
		s := shapes[i]
		l.shapes[s.Shape] = &s
	}
	l.useLearned()
}

// apply is the dashboard's veto: reject a shape, or reset it to a fresh
// candidate.
func (l *learner) apply(c model.TGLexLearnCmd, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.shapes[c.Shape]
	if s == nil {
		return false
	}
	switch c.Action {
	case "reject":
		s.State, s.Why = shapeRejected, "rejected on the dashboard"
	case "reset":
		*s = learnShape{Shape: s.Shape, Kind: s.Kind, State: shapeCandidate}
	default:
		return false
	}
	s.Updated = now
	l.useLearned()
	l.persist(s)
	return true
}

func (l *learner) status() model.TGLearnStatus {
	var st model.TGLearnStatus
	if l == nil {
		return st
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.shapes {
		switch s.State {
		case shapeLearned:
			st.Learned++
		case shapeRejected:
			st.Rejected++
		default:
			st.Candidates++
		}
	}
	return st
}

// hint is the rule read of text for the LLM prompt: the lexicon's reading
// with its confidence and, for a confusing post, up to 3 past LLM reads of
// shapes sharing a word with it.
func (l *learner) hint(text string) string {
	r := lexicon.Read(text)
	h := r.Hint()
	if h == "" && r.Confidence == lexicon.ConfNone {
		return ""
	}
	line := "\nRule read of the new message (a hint; you decide): "
	if h != "" {
		line += h + ", "
	}
	line += "confidence " + r.Confidence
	if len(r.Why) > 0 {
		line += ": " + strings.Join(r.Why, ", ")
	}
	if r.Confidence == lexicon.ConfLow || r.Confidence == lexicon.ConfMedium {
		if ex := l.examples(text); len(ex) > 0 {
			line += "\nSimilar posts read before: " + strings.Join(ex, "; ")
		}
	}
	return line
}

// examples are past reads of shapes sharing a word with text.
func (l *learner) examples(text string) []string {
	if l == nil {
		return nil
	}
	words := map[string]bool{}
	for _, w := range lexicon.Words(text) {
		if w != "#" && len(w) > 2 {
			words[w] = true
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var hits []*learnShape
	for _, s := range l.shapes {
		if s.State == shapeRejected || s.Agree < 2 {
			continue
		}
		for _, w := range strings.Fields(s.Shape) {
			if words[w] {
				hits = append(hits, s)
				break
			}
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].Agree > hits[j].Agree })
	var out []string
	for i, s := range hits {
		if i == 3 {
			break
		}
		out = append(out, fmt.Sprintf("%q was read as %s (%d×)", s.Shape, lexAction[s.Kind], s.Agree))
	}
	return out
}

// saveShape writes one shape to Redis, off the caller's goroutine.
func (svc *Service) saveShape(s learnShape) {
	b, err := json.Marshal(s)
	if err != nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := svc.rdb.HSet(ctx, model.TGLexLearnKey, s.Shape, b).Err(); err != nil {
			log.Printf("[tgsignal] save learned shape: %v", err)
		}
	}()
}

// loadShapes restores the learner's shapes at start.
func (svc *Service) loadShapes(ctx context.Context) {
	l := svc.h.learn
	if l == nil {
		return
	}
	raw, err := svc.rdb.HGetAll(ctx, model.TGLexLearnKey).Result()
	if err != nil {
		log.Printf("[tgsignal] load learned shapes: %v", err)
		return
	}
	shapes := make([]learnShape, 0, len(raw))
	for _, v := range raw {
		var s learnShape
		if json.Unmarshal([]byte(v), &s) == nil && s.Shape != "" {
			shapes = append(shapes, s)
		}
	}
	l.load(shapes)
	st := l.status()
	log.Printf("[tgsignal] 🎓 lexicon shapes: %d learned, %d candidates, %d rejected", st.Learned, st.Candidates, st.Rejected)
}

// lexBackupInterval is how often the learnt shapes are mirrored to MEGA
// (coalesced: an unchanged list uploads nothing).
const lexBackupInterval = 2 * time.Minute

// lexSnapshot reads the whole learnt-shape hash as one JSON object
// {shape: rawShapeJSON}, with the count. encoding/json sorts the map keys, so
// an unchanged hash serializes identically.
func (svc *Service) lexSnapshot(ctx context.Context) ([]byte, int, error) {
	raw, err := svc.rdb.HGetAll(ctx, model.TGLexLearnKey).Result()
	if err != nil {
		return nil, 0, err
	}
	m := make(map[string]json.RawMessage, len(raw))
	for k, v := range raw {
		m[k] = json.RawMessage(v)
	}
	b, err := json.Marshal(m)
	return b, len(m), err
}

// flushLexBackup mirrors the learnt shapes to MEGA when they changed since the
// last flush. Best effort, off the hot path.
func (svc *Service) flushLexBackup(ctx context.Context) {
	if svc.lexBackup == nil {
		return
	}
	blob, n, err := svc.lexSnapshot(ctx)
	if err != nil {
		log.Printf("[tgsignal] lex backup snapshot: %v", err)
		return
	}
	svc.lexBackupMu.Lock()
	same := bytes.Equal(blob, svc.lexBackupLast)
	svc.lexBackupMu.Unlock()
	if same {
		return
	}
	if err := svc.lexBackup.saveRaw(ctx, blob); err != nil {
		log.Printf("[tgsignal] lex backup: %v", err)
		return
	}
	svc.lexBackupMu.Lock()
	svc.lexBackupLast = blob
	svc.lexBackupMu.Unlock()
	log.Printf("[tgsignal] ☁️ learnt lexicon backed up to MEGA (%d shapes)", n)
}

// lexBackupLoop mirrors the learnt shapes to MEGA every lexBackupInterval.
func (svc *Service) lexBackupLoop(ctx context.Context) {
	if svc.lexBackup == nil {
		return
	}
	t := time.NewTicker(lexBackupInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			svc.flushLexBackup(ctx)
		}
	}
}

// restoreLexShapes refills an empty learnt-shape hash from MEGA on a fresh
// Redis, so self-learning survives a VM move. Runs before loadShapes.
func (svc *Service) restoreLexShapes(ctx context.Context) {
	if svc.lexBackup == nil {
		return
	}
	if n, err := svc.rdb.HLen(ctx, model.TGLexLearnKey).Result(); err == nil && n > 0 {
		return // Redis already holds the shapes
	}
	raw, err := svc.lexBackup.loadRaw(ctx)
	if err != nil {
		log.Printf("[tgsignal] lex restore: %v", err)
		return
	}
	var m map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return
	}
	fields := make(map[string]any, len(m))
	for k, v := range m {
		fields[k] = []byte(v)
	}
	if err := svc.rdb.HSet(ctx, model.TGLexLearnKey, fields).Err(); err != nil {
		log.Printf("[tgsignal] lex restore HSet: %v", err)
		return
	}
	// Seed lexBackupLast with the canonical snapshot so the next flush, which
	// re-serializes the hash, does not re-upload an identical list.
	if blob, _, err := svc.lexSnapshot(ctx); err == nil {
		svc.lexBackupMu.Lock()
		svc.lexBackupLast = blob
		svc.lexBackupMu.Unlock()
	}
	log.Printf("[tgsignal] 🎓 learnt lexicon restored from MEGA (%d shapes)", len(m))
}

// lexLearnLoop applies the dashboard's vetoes.
func (svc *Service) lexLearnLoop(ctx context.Context) {
	for ctx.Err() == nil {
		sub := svc.rdb.Subscribe(ctx, model.TGLexLearnChannel)
		for msg := range sub.Channel() {
			var c model.TGLexLearnCmd
			if json.Unmarshal([]byte(msg.Payload), &c) != nil || svc.h.learn == nil {
				continue
			}
			ok := svc.h.learn.apply(c, time.Now())
			log.Printf("[tgsignal] learned shape %q %s from the dashboard: %v", c.Shape, c.Action, ok)
			// A veto changes the shapes: mirror to MEGA at once (off the loop).
			if ok && svc.lexBackup != nil {
				go func() {
					fctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
					defer cancel()
					svc.flushLexBackup(fctx)
				}()
			}
		}
		_ = sub.Close()
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
