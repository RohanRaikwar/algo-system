package llmconf

import (
	"context"

	"trading-systemv1/internal/megastate"
)

// Store keeps the settings file.
type Store interface {
	// Load returns the file, nil when none is saved.
	Load(ctx context.Context) ([]byte, error)
	Save(ctx context.Context, raw []byte) error
	// Reset makes the next Load look anew.
	Reset()
}

// NewStore is the settings file in MEGA, nil without MEGA credentials. A
// replaced file is deleted for good: it holds keys.
func NewStore(email, password, rootDir string) Store {
	if fakeStore != nil {
		return fakeStore()
	}
	s := megastate.New(email, password, rootDir, FileName)
	if s == nil {
		return nil
	}
	s.Destroy = true
	return s
}

// fakeStore replaces MEGA in binaries built with -tags llmfake.
var fakeStore func() Store
