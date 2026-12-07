package tgsignal

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/model"
)

// Call screenshots. Callers post a call as a text that says BUY with a
// price ("Buy Above ₹200++") and a screenshot that shows the option
// (strike, CE/PE, current price), in either order or as the caption of the
// screenshot. A screenshot is read only as the contract half of such a
// call text; one with no call text in the fragment window is never
// downloaded. The read is cheapest first:
//
//	caption says result/promo ─▶ skipped, not downloaded
//	no call text in the window ─▶ parked (not downloaded); read if one follows
//	same bytes seen today     ─▶ skipped (a repost)
//	local OCR (tesseract)     ─▶ result/promo text: noted, no part
//	                             a contract: its line joins the call text
//	vision model              ─▶ only when OCR finds no contract, capped
//	                             per chat a day
//
// The joined call is the text post's call and goes through the text
// pipeline (regex, LLM check, the channel's wait-for-Active). An image is
// never a call by itself, and a result screenshot never closes a trade.

// imageTools are the image tiers; nil fields are off.
type imageTools struct {
	fetch     func(ctx context.Context, ref *photoRef) ([]byte, error)
	ocr       imageOCR
	vision    func(ctx context.Context, img []byte) (visionRead, error)
	maxPerDay int // vision reads per chat a day (0 = no cap)
	queueCap  int // images waiting for a worker (0 = imageQueueCap)

	start sync.Once
	queue chan imageJob

	mu      sync.Mutex
	day     string
	seen    map[[32]byte]bool // image bytes read today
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
		t.day, t.seen, t.reads = d, map[[32]byte]bool{}, map[int64]int{}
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

// readImage reads m's photo when it goes with a call text (its caption,
// or one in the chat's fragment window); otherwise it parks the photo for
// the window, not downloaded. It returns the reason recorded for the photo.
func (r *router) readImage(m inMsg, now time.Time) string {
	t, fs := r.h.img, r.h.frags
	if t == nil || t.fetch == nil || m.Photo == nil || fs == nil {
		return "image (not read)"
	}
	if reImageResult.MatchString(m.Text) {
		r.imageNote(m, "skipped, caption is a result or promo")
		return "image (result or promo caption, not read)"
	}
	if f, _ := fragmentOf(m, m.Text, false, now); f.callText() {
		fs.takePhoto(m.ChatID, now) // the caption pairs with this image, not an earlier one
		r.queueImage(m, now)
		return "image (caption is the call text, read for the contract)"
	}
	if fs.buyWaiting(m.ChatID, now) {
		r.queueImage(m, now)
		return "image (with a call text, read for the contract)"
	}
	fs.park(m, now)
	return fmt.Sprintf("image (kept %s, read only if a call text follows)", fs.window)
}

// queueImage hands m's photo to the image workers.
func (r *router) queueImage(m inMsg, now time.Time) {
	t := r.h.img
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
		if reImageResult.MatchString(text) {
			r.imageNote(m, "result or promo, no part of a call: "+short(text))
			return
		}
		if r.contractPart(m, contractLine(text), "OCR", now) {
			return
		}
	}
	r.visionTier(m, img, now)
}

// visionTier asks the model for the contract of a paired screenshot OCR
// found none in (or any paired image when OCR is off), within the daily cap.
func (r *router) visionTier(m inMsg, img []byte, now time.Time) {
	t := r.h.img
	if t.vision == nil {
		r.imageNote(m, "no contract read (no vision model)")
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
	log.Printf("[tgsignal] 🖼 image %d:%d vision %dms: kind=%s conf=%s %q", m.ChatID, m.MsgID,
		time.Since(start).Milliseconds(), res.Kind, res.Confidence, res.contract())
	switch k := strings.ToLower(strings.TrimSpace(res.Kind)); {
	case k == "result" || k == "promo":
		r.imageNote(m, "vision: "+k+", no part of a call")
	case !r.contractPart(m, res.contract(), "vision", now):
		r.imageNote(m, "vision: no contract")
	}
}

// contractPart adds text as the image's contract fragment when it names
// a contract; the join with the call text makes the call.
func (r *router) contractPart(m inMsg, text, how string, now time.Time) bool {
	f, ok := fragmentOf(m, text, true, now)
	if !ok || !f.contract {
		return false
	}
	f.buy = false // a broker screen's BUY button is no call text
	r.imageNote(m, "contract read by "+how+": "+short(text))
	if a, ok := r.h.frags.add(f); ok {
		r.routeJoined(a, time.Now())
	}
	return true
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
