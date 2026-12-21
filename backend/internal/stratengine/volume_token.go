package stratengine

import (
	"context"
	"time"

	"trading-systemv1/internal/instruments"
)

// futureResolver finds the current NIFTY future. Satisfied by
// *instruments.InstrumentMaster.
type futureResolver interface {
	NearestFuture(name string, now time.Time) (*instruments.Instrument, error)
}

// refreshVolumeToken is a no-op: only the SR strategy took its volume from
// the NIFTY future; the Telegram path needs no volume token.
func (svc *Service) refreshVolumeToken(ctx context.Context, now time.Time) {}
