package tgsignal

import (
	"context"

	"trading-systemv1/internal/megastate"
)

// channelStore persists the followed-channel list (model.TGChannel JSON) in
// durable, cross-VM storage. A fresh Redis on a new machine is refilled from
// it (loadRaw), and every dashboard edit is mirrored into it (saveRaw). The
// implementation is MEGA, but the interface keeps the restore/backup logic
// testable without MEGA.
type channelStore interface {
	// loadRaw returns the stored JSON, or (nil, nil) when none is stored.
	loadRaw(ctx context.Context) ([]byte, error)
	// saveRaw overwrites the stored JSON.
	saveRaw(ctx context.Context, raw []byte) error
}

// MEGA state files under <rootDir>/state/. Each is one JSON blob mirrored on
// every dashboard edit and restored into a fresh Redis.
const (
	channelBackupName = "tgsignal-channels.json" // followed-channel list
	lexBackupName     = "tgsignal-lexlearn.json" // learnt lexicon shapes
)

type megaChannelStore struct{ s *megastate.Store }

func (m megaChannelStore) loadRaw(ctx context.Context) ([]byte, error)   { return m.s.Load(ctx) }
func (m megaChannelStore) saveRaw(ctx context.Context, raw []byte) error { return m.s.Save(ctx, raw) }

// newMegaChannelStore returns a MEGA-backed store for one state file (name),
// or nil when no MEGA credentials are set (the backup/restore feature is then
// a no-op and behaviour is unchanged).
func newMegaChannelStore(email, password, rootDir, name string) channelStore {
	s := megastate.New(email, password, rootDir, name)
	if s == nil {
		return nil
	}
	return megaChannelStore{s}
}
