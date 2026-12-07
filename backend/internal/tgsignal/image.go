package tgsignal

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/model"
)

// Call screenshots. Only chats marked Vision (TGChannel.Vision) have their
// images read, cheapest tier first, so most images cost no tokens:
//
//	caption says result/promo ─▶ skipped, not downloaded
//	same bytes seen today     ─▶ skipped (a repost)
//	local OCR (tesseract)     ─▶ result/promo text: noted, never a call
//	                             a complete call: routed as a call
//	                             contract or levels only: a fragment
//	                             call-shaped, unparsed: vision tier
//	vision model              ─▶ only for that, capped per chat a day
//
// A call read from an image goes through the text pipeline (regex, LLM
// check, the channel's wait-for-Active). A result screenshot never closes
// a trade.

// imageTools are the image tiers; nil fields are off.
type imageTools struct {
	fetch     func(ctx context.Context, ref *photoRef) ([]byte, error)
	ocr       imageOCR
	vision    func(ctx context.Context, img []byte) (visionRead, error)
	maxPerDay int // vision reads per chat a day (0 = no cap)
	// store keeps today's image calls across restarts (Redis); nil = memory
	// only. fresh=false returns the earlier call's message id.
	store    func(ctx context.Context, day, key string, msgID int) (prev int, fresh bool, err error)
	queueCap int // images waiting for a worker (0 = imageQueueCap)

	start sync.Once
	queue chan imageJob

	mu      sync.Mutex
	day     string
	seen    map[[32]byte]bool // image bytes read today
	calls   map[string]int    // "chat|contract|entry" → call msg id, today
	reads   map[int64]int     // vision reads per chat today
	ocrs    int               // OCR runs today
	dropped int               // images not read today: queue full
	queued  int               // images waiting now
}

// Images are read by imageWorkers workers (the OCR slots) from a bounded
// queue: a burst of photos never piles up goroutines that time out
// unseen; past the queue each image is noted "queue full", never dropped
// silently.
const (
	imageWorkers  = 2
	imageQueueCap = 16
)

type imageJob struct {
	m   inMsg
	now time.Time
}

// newDay resets the daily sets. The caller holds mu.
func (t *imageTools) newDay(now time.Time) {
	if d := now.Format("2006-01-02"); d != t.day {
		t.day, t.seen, t.calls, t.reads = d, map[[32]byte]bool{}, map[string]int{}, map[int64]int{}
		t.ocrs, t.dropped = 0, 0
	}
}

// firstSight reports whether img was not read today, and marks it.
func (t *imageTools) firstSight(img []byte, now time.Time) bool {
	h := sha256.Sum256(img)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.newDay(now)
	if t.seen[h] {
		return false
	}
	t.seen[h] = true
	return true
}

// takeVision books one vision read for chat; false past the cap.
func (t *imageTools) takeVision(chat int64, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.newDay(now)
	if t.maxPerDay > 0 && t.reads[chat] >= t.maxPerDay {
		return false
	}
	t.reads[chat]++
	return true
}

// claimCall marks an image call's contract and entry; it returns the
// earlier call's message id when the same call was read today.
// A store error keeps the memory answer: a Redis fault never loses a call.
func (t *imageTools) claimCall(chat int64, key string, msgID int, now time.Time) (int, bool) {
	k := fmt.Sprintf("%d|%s", chat, key)
	t.mu.Lock()
	t.newDay(now)
	day := t.day
	if prev, ok := t.calls[k]; ok {
		t.mu.Unlock()
		return prev, false
	}
	t.calls[k] = msgID
	t.mu.Unlock()
	if t.store == nil {
		return 0, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	prev, fresh, err := t.store(ctx, day, k, msgID)
	if err != nil {
		log.Printf("[tgsignal] 🖼 image call store: %v (memory only)", err)
		return 0, true
	}
	if !fresh {
		t.mu.Lock()
		if t.day == day {
			t.calls[k] = prev
		}
		t.mu.Unlock()
		return prev, false
	}
	return 0, true
}

// imageStats is the image read's state for the dashboard.
func (t *imageTools) stats(now time.Time) model.TGImageStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.newDay(now)
	s := model.TGImageStatus{OCRToday: t.ocrs, DroppedToday: t.dropped, Queue: t.queued, OCR: t.ocr != nil, Vision: t.vision != nil}
	if len(t.reads) > 0 {
		s.VisionToday = make(map[string]int, len(t.reads))
		for chat, n := range t.reads {
			s.VisionToday[strconv.FormatInt(chat, 10)] = n
		}
	}
	return s
}

// reImageResult is a report of a past trade or an ad, on a caption or in
// a screenshot's text: never a new call.
var reImageResult = regexp.MustCompile(`(?i)\b(target\s*(hit|done|achieved)|targets?\s*achieved|all\s*(targets?|tgts?)|(first|second|third|1st|2nd|3rd)\s*(target|tgt)|trade\s*(running|completed?|done)|same\s*trade|sl\s*hit|stop\s*loss\s*hit|profit\s*booked|booked\s*profit|tgt\s*(paid|done|hit)|achieved|membership|join\s*(now|fast|us|our)|testimonial|p\s*&\s*l|net\s*p(nl|rofit))\b`)

// imageNote records what an image read found (outcome line on the photo
// message).
func (r *router) imageNote(m inMsg, line string) {
	log.Printf("[tgsignal] 🖼 image %d:%d: %s", m.ChatID, m.MsgID, line)
	r.h.noteOutcome(m.ChatID, m.MsgID, "IMAGE: "+line)
}

// readImage reads m's photo off the message path (vision chats only).
func (r *router) readImage(m inMsg, now time.Time) {
	t := r.h.img
	if t == nil || t.fetch == nil || m.Photo == nil || !r.h.chats.isVision(m.ChatID) {
		return
	}
	if reImageResult.MatchString(m.Text) {
		r.imageNote(m, "skipped, caption is a result or promo")
		return
	}
	t.start.Do(func() {
		n := t.queueCap
		if n <= 0 {
			n = imageQueueCap
		}
		t.queue = make(chan imageJob, n)
		for range imageWorkers {
			go r.imageWorker(t.queue)
		}
	})
	r.add(1)
	t.mu.Lock()
	t.newDay(now)
	select {
	case t.queue <- imageJob{m: m, now: now}:
		t.queued++
		t.mu.Unlock()
	default:
		t.dropped++
		t.mu.Unlock()
		r.add(-1)
		r.imageNote(m, fmt.Sprintf("queue full (%d waiting), not read", cap(t.queue)))
	}
}

// imageWorker reads queued images one at a time.
func (r *router) imageWorker(q <-chan imageJob) {
	for j := range q {
		r.readQueued(j)
	}
}

// readQueued downloads one image and reads it. Each stage has its own
// timeout, so time spent waiting in the queue never cuts a read short.
func (r *router) readQueued(j imageJob) {
	defer r.add(-1)
	t, m := r.h.img, j.m
	t.mu.Lock()
	t.queued--
	t.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*visionTimeout)
	img, err := t.fetch(ctx, m.Photo)
	cancel()
	if err != nil {
		r.imageNote(m, "not downloaded: "+err.Error())
		return
	}
	if !t.firstSight(img, j.now) {
		r.imageNote(m, "skipped, same image already read today")
		return
	}
	r.readImageText(m, img, j.now)
}

// readImageText runs the OCR tier, then the vision tier if needed.
func (r *router) readImageText(m inMsg, img []byte, now time.Time) {
	t := r.h.img
	var text string
	if t.ocr != nil {
		start := time.Now()
		t.mu.Lock()
		t.ocrs++
		t.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), ocrTimeout+time.Second)
		var err error
		text, err = t.ocr(ctx, img)
		cancel()
		if err != nil {
			log.Printf("[tgsignal] 🖼 image %d:%d OCR: %v", m.ChatID, m.MsgID, err)
		}
		text = tidyLines(text)
		log.Printf("[tgsignal] 🖼 image %d:%d OCR %dms: %.160q", m.ChatID, m.MsgID, time.Since(start).Milliseconds(), text)
	}
	if text != "" {
		up := normalizeUnderlying(text)
		switch _, err := Parse(text); {
		case reImageResult.MatchString(text):
			r.imageNote(m, "result or promo, no call: "+short(text))
			return
		case err == nil || errors.Is(err, ErrNoSL):
			r.imageCall(m, text, "OCR", now)
			return
		case !reBuy.MatchString(up) && !reContract.MatchString(up):
			r.imageNote(m, "no call (chart or other): "+short(text))
			return
		}
		captionBuy := reBuy.MatchString(normalizeUnderlying(m.Text)) && reHasPrice.MatchString(m.Text)
		if f, ok := fragmentOf(m, contractLine(text), true, now); ok && r.h.frags != nil && (!f.buy || (captionBuy && f.contract)) {
			// Contract or levels only (a broker screen's BUY button
			// does not count when the caption gives the entry): a text
			// BUY post, or the caption, completes it. A card that says
			// BUY but did not parse goes to the model.
			r.imageNote(m, "part of a call: "+short(f.text))
			if a, ok := r.h.frags.add(f); ok {
				r.routeJoined(a, time.Now())
			}
			return
		}
	}
	r.visionTier(m, img, now)
}

// visionTier asks the model about a call-shaped screenshot OCR could not
// read (or any image when OCR is off), within the daily cap.
func (r *router) visionTier(m inMsg, img []byte, now time.Time) {
	t := r.h.img
	if t.vision == nil {
		r.imageNote(m, "call-shaped but unread (no vision model)")
		return
	}
	if !t.takeVision(m.ChatID, now) {
		r.imageNote(m, fmt.Sprintf("vision cap reached (%d today)", t.maxPerDay))
		return
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 2*visionTimeout)
	defer cancel()
	res, err := t.vision(ctx, img)
	if err != nil {
		r.imageNote(m, "vision: "+err.Error())
		return
	}
	text := res.text()
	log.Printf("[tgsignal] 🖼 image %d:%d vision %dms: kind=%s live=%v conf=%s %q", m.ChatID, m.MsgID,
		time.Since(start).Milliseconds(), res.Kind, res.Live, res.Confidence, text)
	switch {
	case !res.tradable():
		r.imageNote(m, fmt.Sprintf("vision: %s (live=%v, %s), no call", res.Kind, res.Live, res.Confidence))
	case text == "":
		r.imageNote(m, "vision: no tradable contract")
	case strings.Contains(text, "BUY ABOVE"):
		r.imageCall(m, text, "vision", now)
	default:
		if f, ok := fragmentOf(m, text, true, now); ok && r.h.frags != nil {
			r.imageNote(m, "part of a call (vision): "+short(text))
			if a, ok := r.h.frags.add(f); ok {
				r.routeJoined(a, time.Now())
			}
		}
	}
}

// imageCall routes a call read from m's image through the text pipeline,
// unless the same contract and entry was already a call today (a recap).
func (r *router) imageCall(m inMsg, text, how string, now time.Time) {
	sig, _ := Parse(text)
	key := fmt.Sprintf("%s%d%s@%d", sig.Underlying, sig.Strike, sig.OptionType, sig.TriggerPaise)
	if prev, ok := r.h.img.claimCall(m.ChatID, key, m.MsgID, now); !ok {
		r.imageNote(m, fmt.Sprintf("repeats call %d, no new call", prev))
		return
	}
	r.imageNote(m, "call read by "+how+": "+short(text))
	if r.h.frags != nil {
		r.h.frags.clear(m.ChatID)
	}
	caption := strings.TrimSpace(m.Text)
	m.Text = "(image) " + text
	if caption != "" {
		m.Text += "\n" + caption
	}
	entry := Entry{ChatID: m.ChatID, MsgID: m.MsgID, ReplyTo: m.ReplyTo, SentAt: m.Sent, Text: m.Text, ReceivedAt: now}
	it := r.newItem(m, now, entry)
	r.add(1)
	r.route(it)
}

// contractLine keeps only the line naming the contract (with the index
// when it is on another line), so the rest of a screenshot (prices,
// buttons, "@ Add to watchlist") never reaches the join. Text without a
// contract is kept whole (levels-only cards).
func contractLine(text string) string {
	up := normalizeUnderlying(text)
	for _, l := range strings.Split(up, "\n") {
		if loc := reContract.FindStringIndex(l); loc != nil {
			line := l[:loc[1]]
			if !reUnderlying.MatchString(line) {
				if u := reUnderlying.FindString(up); u != "" {
					line = u + " " + line
				}
			}
			return strings.TrimSpace(line)
		}
	}
	return text
}

// tidyLines collapses spaces on each line and drops empty lines (the regex
// reads levels line by line).
func tidyLines(s string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// short is text on one line, cut for a note.
func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		return s[:160] + "…"
	}
	return s
}
