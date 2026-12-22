package tgsignal

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

// photoRef locates a message's photo for download.
type photoRef struct {
	ID, AccessHash int64
	FileRef        []byte
	Thumb          string // size type to fetch
}

// photoOf picks the size to read: the largest at most photoMaxSide wide
// (OCR wants resolution), else the smallest above it.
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
			bestW > photoMaxSide && w < bestW,
			w <= photoMaxSide && w > bestW:
			best, bestW = typ, w
		}
	}
	if best == "" {
		return nil
	}
	return &photoRef{ID: p.ID, AccessHash: p.AccessHash, FileRef: p.FileReference, Thumb: best}
}

const (
	photoMaxSide  = 1600
	photoMaxBytes = 4 << 20
	photoTimeout  = 16 * time.Second // one download
)

// downloadPhoto fetches ref over the Telegram client.
func downloadPhoto(ctx context.Context, api *tg.Client, ref *photoRef) ([]byte, error) {
	loc := &tg.InputPhotoFileLocation{ID: ref.ID, AccessHash: ref.AccessHash, FileReference: ref.FileRef, ThumbSize: ref.Thumb}
	var buf bytes.Buffer
	if _, err := downloader.NewDownloader().Download(api, loc).Stream(ctx, &buf); err != nil {
		return nil, err
	}
	if buf.Len() > photoMaxBytes {
		return nil, fmt.Errorf("photo %d bytes, over %d", buf.Len(), photoMaxBytes)
	}
	return buf.Bytes(), nil
}
