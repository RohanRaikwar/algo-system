package tgsignal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/gotd/td/tg"
)

// imageOCR reads the printed text of an image (no tokens).
type imageOCR func(ctx context.Context, img []byte) (string, error)

// ocrTimeout: a tall chart screenshot takes ~4 s on one thread.
const ocrTimeout = 8 * time.Second

// ocrSlots bounds concurrent OCR runs (each one thread).
var ocrSlots = make(chan struct{}, 2)

// tesseractOCR runs the tesseract binary (installed in the runtime image)
// on the image bytes. nil when the binary is missing: images then go
// straight to the vision tier.
func tesseractOCR() imageOCR {
	bin, err := exec.LookPath("tesseract")
	if err != nil {
		return nil
	}
	return func(ctx context.Context, img []byte) (string, error) {
		select {
		case ocrSlots <- struct{}{}:
			defer func() { <-ocrSlots }()
		case <-ctx.Done():
			return "", ctx.Err()
		}
		ctx, cancel := context.WithTimeout(ctx, ocrTimeout)
		defer cancel()
		// --psm 6: one uniform block of text, the layout of a call card.
		cmd := exec.CommandContext(ctx, bin, "stdin", "stdout", "--psm", "6", "-l", "eng")
		cmd.Stdin = bytes.NewReader(img)
		// One thread: about twice as fast here as tesseract's own threads.
		cmd.Env = append(os.Environ(), "OMP_THREAD_LIMIT=1")
		var out, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &stderr
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("tesseract: %v: %.200s", err, stderr.String())
		}
		return strings.TrimSpace(out.String()), nil
	}
}

// DownloadPhoto fetches a message's photo (tools; nil, false when the
// media is not a photo).
func DownloadPhoto(ctx context.Context, api *tg.Client, media tg.MessageMediaClass) ([]byte, bool, error) {
	ref := photoOf(media)
	if ref == nil {
		return nil, false, nil
	}
	b, err := downloadPhoto(ctx, api, ref)
	return b, true, err
}

// ExplainImage runs local OCR on img and says what the image read would
// do with it (tools). "" OCR text when tesseract is missing.
func ExplainImage(ctx context.Context, img []byte) (text, verdict string) {
	ocr := tesseractOCR()
	if ocr == nil {
		return "", "tesseract not installed"
	}
	raw, err := ocr(ctx, img)
	if err != nil {
		return "", "OCR: " + err.Error()
	}
	text = tidyLines(raw)
	up := normalizeUnderlying(text)
	sig, perr := Parse(text)
	switch {
	case text == "":
		return text, "no text"
	case reImageResult.MatchString(text):
		return text, "result or promo: never a call"
	case perr == nil || errors.Is(perr, ErrNoSL):
		return text, fmt.Sprintf("CALL by OCR: %s %d%s above %d SL %d targets %v", sig.Underlying, sig.Strike, sig.OptionType, sig.TriggerPaise, sig.SLPaise, sig.Targets)
	case !reBuy.MatchString(up) && !reContract.MatchString(up):
		return text, "no call (chart or other)"
	case !reBuy.MatchString(up):
		return text, "part of a call (fragment): " + perr.Error()
	}
	return text, "call-shaped, OCR could not parse (" + perr.Error() + "): goes to the vision model"
}
