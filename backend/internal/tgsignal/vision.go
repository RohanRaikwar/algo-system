package tgsignal

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

// Some callers post the contract only inside a chart image and the entry
// as text. The image is read by a vision model; what it names (index,
// strike, CE/PE, maybe levels) becomes a fragment for the join
// (fragments.go). An image never trades by itself: the join needs a text
// post that says BUY.

// photoRef locates a message's photo for download.
type photoRef struct {
	ID, AccessHash int64
	FileRef        []byte
	Thumb          string // size type to fetch
}

// photoOf picks a readable size of a message photo (the smallest at least
// visionMinSide wide, else the largest).
func photoOf(media tg.MessageMediaClass) *photoRef {
	mp, ok := media.(*tg.MessageMediaPhoto)
	if !ok {
		return nil
	}
	p, ok := mp.Photo.(*tg.Photo)
	if !ok {
		return nil
	}
	best, bestW := "", 0
	for _, s := range p.Sizes {
		var typ string
		var w int
		switch v := s.(type) {
		case *tg.PhotoSize:
			typ, w = v.Type, v.W
		case *tg.PhotoSizeProgressive:
			typ, w = v.Type, v.W
		default:
			continue
		}
		switch {
		case best == "",
			bestW < visionMinSide && w > bestW,
			w >= visionMinSide && w < bestW:
			best, bestW = typ, w
		}
	}
	if best == "" {
		return nil
	}
	return &photoRef{ID: p.ID, AccessHash: p.AccessHash, FileRef: p.FileReference, Thumb: best}
}

const (
	visionMinSide  = 800
	visionMaxBytes = 2 << 20
	visionTimeout  = 8 * time.Second
)

// downloadPhoto fetches ref over the Telegram client.
func downloadPhoto(ctx context.Context, api *tg.Client, ref *photoRef) ([]byte, error) {
	loc := &tg.InputPhotoFileLocation{ID: ref.ID, AccessHash: ref.AccessHash, FileReference: ref.FileRef, ThumbSize: ref.Thumb}
	var buf bytes.Buffer
	if _, err := downloader.NewDownloader().Download(api, loc).Stream(ctx, &buf); err != nil {
		return nil, err
	}
	if buf.Len() > visionMaxBytes {
		return nil, fmt.Errorf("photo %d bytes, over %d", buf.Len(), visionMaxBytes)
	}
	return buf.Bytes(), nil
}

// visionRead is what a call image says. Every field may be empty.
type visionRead struct {
	IsCall     bool     `json:"is_call"`
	Underlying string   `json:"underlying"`
	Strike     int64    `json:"strike"`
	OptionType string   `json:"option_type"`
	Entry      string   `json:"entry"`
	SL         string   `json:"sl"`
	Targets    []string `json:"targets"`
}

// text writes r as a call line the regex reads: "NIFTY 26000 CE", then
// any levels. "" when the image names no tradable contract.
func (r visionRead) text() string {
	u := normalizeUnderlying(r.Underlying)
	opt := strings.ToUpper(strings.TrimSpace(r.OptionType))
	if o, ok := optionTypeSynonyms[opt]; ok {
		opt = o
	}
	if !r.IsCall || !supported[u] || r.Strike <= 0 || (opt != "CE" && opt != "PE") {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %d %s", u, r.Strike, opt)
	if p := positivePrice(r.Entry); p != "" {
		b.WriteString("\nBUY ABOVE " + p)
	}
	if p := positivePrice(r.SL); p != "" {
		b.WriteString("\nSL " + p)
	}
	var ts []string
	for _, t := range r.Targets {
		if p := positivePrice(t); p != "" {
			ts = append(ts, p)
		}
	}
	if len(ts) > 0 {
		b.WriteString("\nTARGET " + strings.Join(ts, "/"))
	}
	return b.String()
}

// positivePrice keeps a positive number, "" otherwise.
func positivePrice(s string) string {
	m := cleanPrice(s)
	if v, err := strconv.ParseFloat(m, 64); err != nil || v <= 0 {
		return ""
	}
	return m
}

const visionPrompt = `This image was posted in an Indian options trading Telegram channel.
If it shows an option buy call, read it. Reply with one JSON object only, with exactly these keys:
is_call (true only when the image names an index option to buy), underlying (NIFTY, BANKNIFTY or SENSEX, else ""),
strike (number, 0 if none), option_type ("CE" or "PE", else ""), entry (price as text, "" if none),
sl (stop loss price as text, "" if none), targets (array of price texts, [] if none).
Read only what the image shows. Never guess a strike or price.`

// visionReader reads call images on an OpenAI-compatible API.
type visionReader struct {
	baseURL, apiKey, model string
	client                 *http.Client
}

func newVisionReader(baseURL, apiKey, model string) *visionReader {
	return &visionReader{baseURL: strings.TrimRight(baseURL, "/"), apiKey: apiKey, model: model, client: &http.Client{Timeout: visionTimeout}}
}

// Read asks the model what img shows.
func (v *visionReader) Read(ctx context.Context, img []byte) (visionRead, error) {
	mime := http.DetectContentType(img)
	if !strings.HasPrefix(mime, "image/") {
		mime = "image/jpeg"
	}
	req := map[string]any{
		"model":           v.model,
		"temperature":     0,
		"max_tokens":      300,
		"response_format": map[string]any{"type": "json_object"},
		"messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": visionPrompt},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(img)}},
		}}},
	}
	body, err := json.Marshal(req)
	if err != nil {
		return visionRead{}, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, v.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return visionRead{}, err
	}
	hr.Header.Set("Authorization", "Bearer "+v.apiKey)
	hr.Header.Set("Content-Type", "application/json")
	resp, err := v.client.Do(hr)
	if err != nil {
		return visionRead{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return visionRead{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return visionRead{}, fmt.Errorf("HTTP %d: %.300s", resp.StatusCode, raw)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return visionRead{}, fmt.Errorf("%w: %.200s", errBadJSON, raw)
	}
	var r visionRead
	if err := json.Unmarshal([]byte(extractJSON(out.Choices[0].Message.Content)), &r); err != nil {
		return visionRead{}, fmt.Errorf("%w: %v", errBadJSON, err)
	}
	return r, nil
}

// extractJSON cuts the first {...} object out of s (models sometimes wrap
// it in prose or a code fence).
func extractJSON(s string) string {
	i, j := strings.IndexByte(s, '{'), strings.LastIndexByte(s, '}')
	if i < 0 || j < i {
		return s
	}
	return s[i : j+1]
}

// imageReader fetches and reads one message photo; set by the service.
type imageReader func(ctx context.Context, ref *photoRef) (visionRead, error)

// readImage reads m's photo off the message path and offers what it
// names to the fragment buffer. A join it completes routes the call.
func (r *router) readImage(m inMsg, now time.Time) {
	h := r.h
	if h.readPhoto == nil || h.frags == nil || m.Photo == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*visionTimeout)
		defer cancel()
		start := time.Now()
		res, err := h.readPhoto(ctx, m.Photo)
		if err != nil {
			log.Printf("[tgsignal] 🖼 image %d:%d not read: %v", m.ChatID, m.MsgID, err)
			h.noteOutcome(m.ChatID, m.MsgID, "IMAGE_UNREAD: "+err.Error())
			return
		}
		text := res.text()
		log.Printf("[tgsignal] 🖼 image %d:%d read in %dms: %q", m.ChatID, m.MsgID, time.Since(start).Milliseconds(), text)
		if text == "" {
			h.noteOutcome(m.ChatID, m.MsgID, "IMAGE: no call contract")
			return
		}
		h.noteOutcome(m.ChatID, m.MsgID, "IMAGE: "+strings.ReplaceAll(text, "\n", " | "))
		f, ok := fragmentOf(m, text, true, now)
		if !ok {
			return
		}
		if a, ok := h.frags.add(f); ok {
			r.routeJoined(a, time.Now())
		}
	}()
}
