package gateway

import (
	"context"
	"os"
	"strings"

	"trading-systemv1/internal/megastate"
)

// MEGA mirror for WebAuthn credentials: one JSON file at
// <root>/state/webauthn-creds.json, beside the Telegram channel backup. nil
// when MEGA is not configured, which makes the mirror a no-op (Redis stays the
// source of truth).

const webauthnBackupName = "webauthn-creds.json"

type megaCredStore struct{ s *megastate.Store }

func (m megaCredStore) load(ctx context.Context) ([]byte, error)   { return m.s.Load(ctx) }
func (m megaCredStore) save(ctx context.Context, raw []byte) error { return m.s.Save(ctx, raw) }

// newMegaCredStore returns a MEGA-backed mirror, or nil when no credentials set.
func newMegaCredStore() credDurable {
	s := megastate.New(strings.TrimSpace(os.Getenv("MEGA_EMAIL")), strings.TrimSpace(os.Getenv("MEGA_PASSWORD")),
		strings.TrimSpace(os.Getenv("MEGA_ROOT_DIR")), webauthnBackupName)
	if s == nil {
		return nil
	}
	return megaCredStore{s}
}
