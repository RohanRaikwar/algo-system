package tgsignal

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

const visionChat = 42

// fakeImages counts each tier's calls; ocrText and visionRes answer.
type fakeImages struct {
	fetches, ocrs, visions atomic.Int32
	ocrText                func(img []byte) string
	visionRes              visionRead
}

func (f *fakeImages) tools(maxPerDay int) *imageTools {
	return &imageTools{
		fetch: func(_ context.Context, ref *photoRef) ([]byte, error) {
			f.fetches.Add(1)
			return []byte{byte(ref.ID)}, nil // same id = same bytes
		},
		ocr: func(_ context.Context, img []byte) (string, error) {
			f.ocrs.Add(1)
			return f.ocrText(img), nil
		},
		vision: func(context.Context, []byte) (visionRead, error) {
			f.visions.Add(1)
			return f.visionRes, nil
		},
		maxPerDay: maxPerDay,
	}
}

func newImagePipeline(t *testing.T, f *fakeImages, vision bool) (*handler, *safeSink, *Journal) {
	h, s, j := newPipeline(t, &scriptReader{res: joinReader}, true)
	h.frags = newFragments(2 * time.Minute)
	h.defs = prodDefaults
	h.img = f.tools(2)
	if vision {
		h.chats.setVision([]int64{visionChat})
	}
	return h, s, j
}

func photo(id int, photoID int64, caption string) inMsg {
	m := at(id, caption, tNow)
	m.Photo = &photoRef{ID: photoID}
	return m
}

const ocrCall = "NIFTY 26000 CE\nBUY ABOVE 200\nSL 188\nTARGET 220"

// A call card in a vision chat is read by OCR alone and trades like a
// text call; the vision model is not called.
func TestImageOCRCallNoModel(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return ocrCall }}
	h, s, _ := newImagePipeline(t, f, true)
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.waitIdle()
	c, _ := s.counts()
	if c != 1 || f.visions.Load() != 0 {
		t.Fatalf("calls %d, vision reads %d", c, f.visions.Load())
	}
	if got := s.calls[0]; got.MsgID != 1 || got.Strike != 26000 || got.TriggerPaise != 20000 || got.SLPaise != 18800 {
		t.Fatalf("call %+v", got)
	}
	h.r.dispatch(reply(2, 1, "Active"), tNow)
	h.r.waitIdle()
	if a := s.actions(); len(a) != 1 || a[0] != string(model.TGActivate) {
		t.Fatalf("follow-ups %v", a)
	}
}

// Text-only chats never download images.
func TestImageTextChatNotDownloaded(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return ocrCall }}
	h, s, j := newImagePipeline(t, f, false)
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 || f.fetches.Load() != 0 {
		t.Fatalf("calls %d, fetches %d", c, f.fetches.Load())
	}
	if v, _ := verdictOf(t, j, 1); v != VerdictMedia {
		t.Fatalf("verdict %s", v)
	}
}

// A caption that reports a result skips the download.
func TestImageResultCaptionSkipped(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return ocrCall }}
	h, s, _ := newImagePipeline(t, f, true)
	h.r.dispatch(photo(1, 1, "Target done ✅ achieved, join now"), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 || f.fetches.Load() != 0 {
		t.Fatalf("calls %d, fetches %d", c, f.fetches.Load())
	}
}

// P&L cards and charts: no call, no model call.
func TestImageResultsAndChartsNoCall(t *testing.T) {
	texts := map[byte]string{
		1: "NIFTY 26000 CE\nBUY ABOVE 200\nTARGET HIT 240 ✅\nProfit booked +12,400",
		2: "NIFTY 15m chart\nSupport 25850 Resistance 26100",
		3: "Premium F&O Club membership\nJoin now",
	}
	f := &fakeImages{ocrText: func(img []byte) string { return texts[img[0]] }}
	h, s, _ := newImagePipeline(t, f, true)
	for i := 1; i <= 3; i++ {
		h.r.dispatch(photo(i, int64(i), ""), tNow)
	}
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 || f.visions.Load() != 0 {
		t.Fatalf("calls %d, vision reads %d", c, f.visions.Load())
	}
}

// A call card OCR garbles goes to the model, once; a live sure read
// trades, anything else does not.
func TestImageVisionFallback(t *testing.T) {
	f := &fakeImages{
		ocrText:   func([]byte) string { return "NIFTY 26O00 CE BUY ABOV 2O0" },
		visionRes: visionRead{Kind: "new_call", Live: true, Confidence: "high", IsCall: true, Underlying: "NIFTY", Strike: 26000, OptionType: "CE", Entry: "200", SL: "188"},
	}
	h, s, _ := newImagePipeline(t, f, true)
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 || f.visions.Load() != 1 {
		t.Fatalf("calls %d, vision reads %d", c, f.visions.Load())
	}

	// Not live (a report): no call.
	f2 := &fakeImages{
		ocrText:   func([]byte) string { return "NIFTY 26O00 CE BUY ABOV 2O0" },
		visionRes: visionRead{Kind: "result", Live: false, Confidence: "high", IsCall: true, Underlying: "NIFTY", Strike: 26000, OptionType: "CE", Entry: "200"},
	}
	h2, s2, _ := newImagePipeline(t, f2, true)
	h2.r.dispatch(photo(1, 1, ""), tNow)
	h2.r.waitIdle()
	if c, _ := s2.counts(); c != 0 {
		t.Fatalf("result read traded: %+v", s2.calls)
	}
}

// The daily cap stops model reads; OCR still runs.
func TestImageVisionCap(t *testing.T) {
	f := &fakeImages{
		ocrText:   func([]byte) string { return "NIFTY CE BUY ABOV" },
		visionRes: visionRead{Kind: "chart"},
	}
	h, _, _ := newImagePipeline(t, f, true) // cap 2
	for i := 1; i <= 4; i++ {
		h.r.dispatch(photo(i, int64(i), ""), tNow)
	}
	h.r.waitIdle()
	if f.visions.Load() != 2 || f.ocrs.Load() != 4 {
		t.Fatalf("vision reads %d (cap 2), OCR %d", f.visions.Load(), f.ocrs.Load())
	}
}

// The same screenshot twice is read once; the same call on a new image
// is a recap, not a second call.
func TestImageRepostAndRecap(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return ocrCall }}
	h, s, _ := newImagePipeline(t, f, true)
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.dispatch(photo(2, 1, ""), tNow) // same bytes
	h.r.dispatch(photo(3, 3, ""), tNow) // new bytes, same call
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 || f.ocrs.Load() != 2 {
		t.Fatalf("calls %d, OCR reads %d", c, f.ocrs.Load())
	}
}

// A contract-only screenshot joins a text BUY post.
func TestImageContractJoinsText(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return "NIFTY 26000 CE" }}
	h, s, _ := newImagePipeline(t, f, true)
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.waitIdle()
	h.r.dispatch(at(2, "Buy Above ₹200++", tNow), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 || f.visions.Load() != 0 {
		t.Fatalf("calls %d, vision reads %d", c, f.visions.Load())
	}
	if got := s.calls[0]; got.MsgID != 2 || got.Strike != 26000 {
		t.Fatalf("call %+v", got)
	}
}

// A burst of photos past the queue is noted "queue full", never dropped
// silently; the rest are all read.
func TestImageQueueFullNoted(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return "chart" }}
	h, _, _ := newImagePipeline(t, f, true)
	gate := make(chan struct{})
	var fetching atomic.Int32
	fetch := h.img.fetch
	h.img.fetch = func(ctx context.Context, ref *photoRef) ([]byte, error) {
		fetching.Add(1)
		<-gate
		return fetch(ctx, ref)
	}
	h.img.queueCap = 4
	// Both workers busy, then 4 queued, then 3 over.
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.dispatch(photo(2, 2, ""), tNow)
	for deadline := time.Now().Add(2 * time.Second); fetching.Load() < imageWorkers; {
		if time.Now().After(deadline) {
			t.Fatal("workers did not start")
		}
		time.Sleep(time.Millisecond)
	}
	for i := 3; i <= 9; i++ {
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

// The day's image calls outlive a restart: the same call on an image
// after a restart is a recap, not a new call.
func TestImageRecapAfterRestart(t *testing.T) {
	var mu sync.Mutex
	saved := map[string]int{}
	store := func(_ context.Context, day, key string, msgID int) (int, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if prev, ok := saved[day+key]; ok {
			return prev, false, nil
		}
		saved[day+key] = msgID
		return 0, true, nil
	}
	f := &fakeImages{ocrText: func([]byte) string { return ocrCall }}
	h, s, _ := newImagePipeline(t, f, true)
	h.img.store = store
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 {
		t.Fatalf("calls %d", c)
	}
	h2, s2, _ := newImagePipeline(t, f, true) // restarted: empty memory
	h2.img.store = store
	h2.r.dispatch(photo(5, 5, ""), tNow)
	h2.r.waitIdle()
	if c, _ := s2.counts(); c != 0 {
		t.Fatalf("recap after restart traded: calls %d", c)
	}
}

// A store fault keeps the call (memory answer).
func TestImageStoreErrorKeepsCall(t *testing.T) {
	f := &fakeImages{ocrText: func([]byte) string { return ocrCall }}
	h, s, _ := newImagePipeline(t, f, true)
	h.img.store = func(context.Context, string, string, int) (int, bool, error) {
		return 0, false, errors.New("redis down")
	}
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 {
		t.Fatalf("calls %d", c)
	}
}
