package gateway

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"strings"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/megastate"
	"trading-systemv1/internal/model"
)

// tradingBackupName is the dashboard's system settings (kill switch, Real
// orders switch) in MEGA, so they survive a restart with an empty Redis or a
// move to another server.
const tradingBackupName = "system-settings.json"

// tradingBackup is the MEGA copy of the stored trading config.
type tradingBackup interface {
	Load(ctx context.Context) ([]byte, error)
	Save(ctx context.Context, raw []byte) error
}

// newTradingBackup is the MEGA file, nil without MEGA credentials.
func newTradingBackup() tradingBackup {
	s := megastate.New(strings.TrimSpace(os.Getenv("MEGA_EMAIL")), strings.TrimSpace(os.Getenv("MEGA_PASSWORD")),
		strings.TrimSpace(os.Getenv("MEGA_ROOT_DIR")), tradingBackupName)
	if s == nil {
		return nil
	}
	return s
}

// saveTradingBackup mirrors cfg to MEGA in the background; a failure is
// logged, never returned (Redis already holds the setting).
func saveTradingBackup(b tradingBackup, cfg []byte) {
	if b == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := b.Save(ctx, cfg); err != nil {
			log.Printf("[api_gateway] ⚠️ system settings not saved to MEGA: %v", err)
		}
	}()
}

// restoreTradingConfig puts the MEGA copy back into Redis when Redis holds
// none (restart on a fresh Redis, new server), and tells stratengine. It
// returns whether it restored. Redis stays the live copy otherwise.
func restoreTradingConfig(ctx context.Context, rdb *goredis.Client, b tradingBackup) bool {
	if b == nil || rdb == nil {
		return false
	}
	if _, err := rdb.Get(ctx, model.TradingConfigKey).Result(); err == nil {
		return false
	} else if err != goredis.Nil {
		log.Printf("[api_gateway] ⚠️ system settings: Redis read failed: %v", err)
		return false
	}
	lctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	raw, err := b.Load(lctx)
	if err != nil {
		log.Printf("[api_gateway] ⚠️ system settings: MEGA read failed: %v", err)
		return false
	}
	if len(raw) == 0 || !json.Valid(raw) {
		return false
	}
	if err := rdb.Set(ctx, model.TradingConfigKey, raw, 0).Err(); err != nil {
		log.Printf("[api_gateway] ⚠️ system settings: restore to Redis failed: %v", err)
		return false
	}
	_ = rdb.Publish(ctx, model.TradingConfigChannel, string(raw)).Err()
	log.Printf("[api_gateway] ✅ system settings restored from MEGA")
	return true
}
