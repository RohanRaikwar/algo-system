package tgsignal

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

const imageChat = 42

// fakeImages counts downloads and OCR runs; ocrText answers.
type fakeImages struct {
	fetches, ocrs atomic.Int32
	ocrText       func(img []byte) string
}

func (f *fakeImages) tools() *imageTools {
	return &imageTools{
		fetch: func(_ context.Context, ref *photoRef) ([]byte, error) {
			f.fetches.Add(1)
			return []byte{byte(ref.ID)}, nil // same id = same bytes
		},
		ocr: func(_ context.Context, img []byte) (string, error) {
			f.ocrs.Add(1)
			return f.ocrText(img), nil
		},
	}
}

func newImagePipeline(t *testing.T, f *fakeImages) (*handler, *safeSink, *Journal) {
	h, s, j := newPipeline(t, &scriptReader{res: joinReader}, true)
	h.frags = newFragments(2 * time.Minute)
	h.defs = prodDefaults
	h.img = f.tools()
	return h, s, j
}

func photo(id int, photoID int64, caption string) inMsg {
	m := at(id, caption, tNow)
	m.Photo = &photoRef{ID: photoID}
	return m
}

func photoAt(id int, photoID int64, caption string, sent time.Time) inMsg {
	m := at(id, caption, sent)
	m.Photo = &photoRef{ID: photoID}
	return m
}

// A broker screen: the contract, the current price, a BUY button.
const ocrScreen = "NIFTY 08 DEC 26000 CE\n205.50 +12.40 (6.4%)\nBUY SELL\n@) Add to watchlist"

// Call text, then the screenshot: one call on the text post, the contract
// from the image, the entry from the text; no model read.
func TestImageTextThenScreenshot(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return ocrScreen }}
	h, s, _ := newImagePipeline(t, f)
	h.r.dispatch(at(1, "Buy Above ₹200++", tNow), tNow)
	h.r.waitIdle()
	h.r.dispatch(photoAt(2, 2, "", tNow.Add(20*time.Second)), tNow.Add(20*time.Second))
	h.r.waitIdle()
	c, _ := s.counts()
	if c != 1 {
		t.Fatalf("calls %d", c)
	}
	if got := s.calls[0]; got.MsgID != 1 || got.Underlying != "NIFTY" || got.Strike != 26000 || got.OptionType != "CE" || got.TriggerPaise != 20000 {
		t.Fatalf("call %+v", got)
	}
	h.r.dispatch(reply(3, 1, "Active"), tNow.Add(30*time.Second))
	h.r.waitIdle()
	if a := s.actions(); len(a) != 1 || a[0] != string(model.TGActivate) {
		t.Fatalf("follow-ups %v", a)
	}
}

// Screenshot, then the call text: the photo is not downloaded until the
// text comes, then read and joined.
func TestImageScreenshotThenText(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return ocrScreen }}
	h, s, j := newImagePipeline(t, f)
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.waitIdle()
	if f.fetches.Load() != 0 {
		t.Fatalf("photo downloaded with no call text")
	}
	if v, _ := verdictOf(t, j, 1); v != VerdictMedia {
		t.Fatalf("verdict %s", v)
	}
	later := tNow.Add(30 * time.Second)
	h.r.dispatch(at(2, "Buy Above ₹200++", later), later)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 || f.fetches.Load() != 1 {
		t.Fatalf("calls %d, fetches %d", c, f.fetches.Load())
	}
	if got := s.calls[0]; got.MsgID != 2 || got.Strike != 26000 || got.TriggerPaise != 20000 {
		t.Fatalf("call %+v", got)
	}
}

// A screenshot alone is never downloaded, even a full call card.
func TestImageAloneNotRead(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return "NIFTY 26000 CE\nBUY ABOVE 200\nSL 188\nTARGET 220" }}
	h, s, j := newImagePipeline(t, f)
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 || f.fetches.Load() != 0 {
		t.Fatalf("calls %d, fetches %d", c, f.fetches.Load())
	}
	if v, reason := verdictOf(t, j, 1); v != VerdictMedia {
		t.Fatalf("verdict %s %s", v, reason)
	}
}

// Past the window the text and the screenshot are not paired.
func TestImageOutsideWindowNotRead(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return ocrScreen }}
	h, s, _ := newImagePipeline(t, f)
	h.r.dispatch(at(1, "Buy Above ₹200++", tNow), tNow)
	h.r.waitIdle()
	late := tNow.Add(3 * time.Minute)
	h.r.dispatch(photoAt(2, 2, "", late), late)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 || f.fetches.Load() != 0 {
		t.Fatalf("calls %d, fetches %d", c, f.fetches.Load())
	}
}

// A caption that reports a result skips the download.
func TestImageResultCaptionSkipped(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return ocrScreen }}
	h, s, _ := newImagePipeline(t, f)
	h.r.dispatch(at(1, "Buy Above ₹200++", tNow), tNow)
	h.r.dispatch(photo(2, 2, "Target done ✅ achieved, join now"), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 || f.fetches.Load() != 0 {
		t.Fatalf("calls %d, fetches %d", c, f.fetches.Load())
	}
}

// A paired image that is a P&L card or has no contract: no call.
func TestImagePairedResultNoCall(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return "NIFTY 26000 CE\nTARGET HIT 240 ✅\nProfit booked +12,400" }}
	h, s, _ := newImagePipeline(t, f)
	h.r.dispatch(at(1, "Buy Above ₹200++", tNow), tNow)
	h.r.dispatch(photo(2, 2, ""), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 {
		t.Fatalf("calls %d", c)
	}
}

// OCR finds no contract on a paired screenshot: no call, and the image says
// why.
func TestImageNoContractNoCall(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return "N1FTY 26O00 C€\n205.5" }}
	h, s, j := newImagePipeline(t, f)
	h.r.dispatch(at(1, "Buy Above ₹200++", tNow), tNow)
	h.r.dispatch(photo(2, 2, ""), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 || f.ocrs.Load() != 1 {
		t.Fatalf("calls %d, OCR reads %d", c, f.ocrs.Load())
	}
	var n int
	if err := j.db.QueryRow(`SELECT count(*) FROM messages WHERE msg_id = 2 AND reason || outcome LIKE '%no contract read by OCR%'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("not noted: %d %v", n, err)
	}
}

// The same screenshot twice is read once.
func TestImageRepostReadOnce(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return "chart" }}
	h, _, _ := newImagePipeline(t, f)
	h.r.dispatch(at(1, "Buy Above ₹200++", tNow), tNow)
	h.r.dispatch(photo(2, 7, ""), tNow)
	h.r.dispatch(photo(3, 7, ""), tNow) // same bytes
	h.r.waitIdle()
	if f.ocrs.Load() != 1 {
		t.Fatalf("OCR reads %d", f.ocrs.Load())
	}
}

// A burst of paired photos past the queue is noted "queue full", never
// dropped silently; the rest are all read.
func TestImageQueueFullNoted(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return "chart" }}
	h, _, _ := newImagePipeline(t, f)
	gate := make(chan struct{})
	var fetching atomic.Int32
	fetch := h.img.fetch
	h.img.fetch = func(ctx context.Context, ref *photoRef) ([]byte, error) {
		fetching.Add(1)
		<-gate
		return fetch(ctx, ref)
	}
	h.img.queueCap = 4
	h.r.dispatch(at(1, "Buy Above ₹200++", tNow), tNow)
	h.r.waitIdle()
	// Both workers busy, then 4 queued, then 3 over.
	h.r.dispatch(photo(2, 2, ""), tNow)
	h.r.dispatch(photo(3, 3, ""), tNow)
	for deadline := time.Now().Add(2 * time.Second); fetching.Load() < imageWorkers; {
		if time.Now().After(deadline) {
			t.Fatal("workers did not start")
		}
		time.Sleep(time.Millisecond)
	}
	for i := 4; i <= 10; i++ {
		h.r.dispatch(photo(i, int64(i), ""), tNow)
	}
	if st := h.img.stats(tNow); st.Queue != 4 || st.DroppedToday != 3 {
		t.Fatalf("stats %+v", st)
	}
	close(gate)
	h.r.waitIdle()
	if st := h.img.stats(tNow); f.ocrs.Load() != 6 || st.OCRToday != 6 || st.Queue != 0 {
		t.Fatalf("OCR reads %d, stats %+v", f.ocrs.Load(), st)
	}
}
