package tgsignal

import (
	"context"
	"os"
	"testing"
)

// Real OCR on two generated cards: alone neither is read; with a call
// text the call card gives the contract, the P&L card is a result. Skipped where tesseract is not
// installed (it is in the runtime image).
func TestTesseractRealCards(t *testing.T) {
	ocr := tesseractOCR()
	if ocr == nil {
		t.Skip("tesseract not installed")
	}
	cards := map[int64]string{1: "testdata/images/call_card.png", 2: "testdata/images/pnl_card.png"}
	imgs := map[int64][]byte{}
	for id, path := range cards {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		imgs[id] = b
	}
	f := &fakeImages{}
	h, s, _ := newImagePipeline(t, f)
	h.img.fetch = func(_ context.Context, ref *photoRef) ([]byte, error) { return imgs[ref.ID], nil }
	h.img.ocr = ocr
	// Alone, neither card is downloaded.
	h.r.dispatch(photo(1, 1, ""), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 0 {
		t.Fatalf("image alone traded: %+v", s.calls)
	}
	// With a call text, the call card's contract joins it.
	h.r.dispatch(at(5, "BUY ABOVE 200", tNow), tNow)
	h.r.waitIdle()
	c, _ := s.counts()
	if c != 1 || f.visions.Load() != 0 {
		t.Fatalf("calls %d (want 1), vision reads %d", c, f.visions.Load())
	}
	got := s.calls[0]
	if got.MsgID != 5 || got.Underlying != "NIFTY" || got.Strike != 26000 || got.OptionType != "CE" || got.TriggerPaise != 20000 {
		t.Fatalf("call %+v", got)
	}
	// The P&L card next to a call text is no part of it.
	h.r.dispatch(at(6, "BUY ABOVE 150", tNow), tNow)
	h.r.dispatch(photo(7, 2, ""), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 {
		t.Fatalf("P&L card traded: %+v", s.calls)
	}
}

// Dec 7, PFC: the contract only on a broker screen (NIFTY 08 DEC 25650
// CE), the entry in the caption "Buy Above ₹200++". The image and its
// caption join into the call; no model read.
func TestTesseractBrokerScreenWithCaption(t *testing.T) {
	ocr := tesseractOCR()
	if ocr == nil {
		t.Skip("tesseract not installed")
	}
	img, err := os.ReadFile("testdata/images/pfc_contract_screen.jpg")
	if err != nil {
		t.Fatal(err)
	}
	chart, err := os.ReadFile("testdata/images/pfc_chart_running.jpg")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeImages{}
	h, s, _ := newImagePipeline(t, f)
	h.img.fetch = func(_ context.Context, ref *photoRef) ([]byte, error) {
		if ref.ID == 2 {
			return chart, nil
		}
		return img, nil
	}
	h.img.ocr = ocr
	h.r.dispatch(photo(1, 1, "Buy Above ₹200++"), tNow)
	h.r.waitIdle()
	c, _ := s.counts()
	if c != 1 || f.visions.Load() != 0 {
		t.Fatalf("calls %d, vision reads %d", c, f.visions.Load())
	}
	if got := s.calls[0]; got.MsgID != 1 || got.Underlying != "NIFTY" || got.Strike != 25650 || got.OptionType != "CE" || got.TriggerPaise != 20000 {
		t.Fatalf("call %+v", got)
	}
	// The same trade's chart posted as "Trade Running!": skipped on the
	// caption, never downloaded.
	h.r.dispatch(photo(2, 2, "Trade Running!"), tNow)
	h.r.waitIdle()
	if c, _ := s.counts(); c != 1 {
		t.Fatalf("chart traded: %+v", s.calls)
	}
}
