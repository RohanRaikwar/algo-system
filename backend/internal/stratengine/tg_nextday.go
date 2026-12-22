package stratengine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
)

// BTST / "for tomorrow" calls are not armed today. armTGSignal parks them in
// Redis (model.TGNextDayKey, a hash keyed by call.Key()); nextDayArmLoop arms
// them at the next trading session's open. Parked calls survive a restart.

// parkMaxAge drops a parked call never armed within this span (missed sessions
// from prolonged downtime), so a stale BTST never trades days late.
const parkMaxAge = 3 * 24 * time.Hour

// parkNextDay stores a next-day call. The test hook (parkHook) captures it
// instead of Redis.
func (svc *Service) parkNextDay(ctx context.Context, call model.TGSignal) error {
	if svc.parkHook != nil {
		return svc.parkHook(call)
	}
	if svc.redisWriter == nil {
		return nil
	}
	data, err := json.Marshal(call)
	if err != nil {
		return err
	}
	return svc.redisWriter.Client().HSet(ctx, model.TGNextDayKey, call.Key(), data).Err()
}

// loadNextDay returns every parked call.
func (svc *Service) loadNextDay(ctx context.Context) []model.TGSignal {
	if svc.redisWriter == nil {
		return nil
	}
	m, err := svc.redisWriter.Client().HGetAll(ctx, model.TGNextDayKey).Result()
	if err != nil {
		log.Printf("[stratengine] next-day: load failed: %v", err)
		return nil
	}
	var calls []model.TGSignal
	for _, v := range m {
		var c model.TGSignal
		if err := json.Unmarshal([]byte(v), &c); err == nil {
			calls = append(calls, c)
		}
	}
	return calls
}

// dropNextDay removes a parked call by key.
func (svc *Service) dropNextDay(ctx context.Context, key string) {
	if svc.redisWriter == nil {
		return
	}
	svc.redisWriter.Client().HDel(ctx, model.TGNextDayKey, key)
}

// cancelParked removes the parked call a follow-up ends, so it never arms.
// False when no such call is parked.
func (svc *Service) cancelParked(f model.TGFollowUp) (bool, error) {
	key := f.CallKey()
	if key == "" || svc.redisWriter == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	n, err := svc.redisWriter.Client().HDel(ctx, model.TGNextDayKey, key).Result()
	if err != nil {
		svc.operatorAlert(fmt.Sprintf("Telegram %s of call %s: parked calls not reachable, a parked call would still arm at the next open: %v", f.Action, key, err))
		return false, fmt.Errorf("parked calls: %w", err)
	}
	if n == 0 {
		return false, nil
	}
	svc.publishTGOutcome(ctx, key, "DROPPED", fmt.Sprintf("parked call, caller %s %s", f.Action, f.Key()))
	return true, nil
}

// nextDayArmLoop arms parked BTST calls at each trading session's open.
func (svc *Service) nextDayArmLoop(ctx context.Context) {
	for {
		now := time.Now()
		next := markethours.NextOpen(now)
		wait := next.Sub(now)
		log.Printf("[stratengine] next-day arm scheduled at %s (in %s)", next.In(ist).Format("2006-01-02 15:04:05"), wait.Round(time.Second))

		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		svc.armParkedCalls(ctx, time.Now())
		if ctx.Err() != nil {
			return
		}
		// Past this open before scheduling the next one.
		if !sleepCtx(ctx, time.Minute) {
			return
		}
	}
}

// armParkedCalls arms every parked call (clearing ForNextDay so it is not
// re-parked), dropping ones too old to trade. Each is removed from the store
// whether it arms or is refused.
func (svc *Service) armParkedCalls(ctx context.Context, now time.Time) {
	svc.parkMu.Lock()
	defer svc.parkMu.Unlock()
	svc.armParked(ctx, now, svc.loadNextDay(ctx))
}

// armParked arms the given parked calls (loaded from the store), dropping
// ones too old to trade. Split from armParkedCalls for testing.
func (svc *Service) armParked(ctx context.Context, now time.Time, calls []model.TGSignal) {
	if len(calls) == 0 {
		return
	}
	log.Printf("[stratengine] next-day open: arming %d parked call(s)", len(calls))
	for _, call := range calls {
		key := call.Key()
		svc.dropNextDay(ctx, key)
		if !call.ReceivedAt.IsZero() && now.Sub(call.ReceivedAt) > parkMaxAge {
			log.Printf("[stratengine] next-day: dropping stale parked call %s (from %s)", key, call.ReceivedAt.Format(time.RFC3339))
			svc.publishTGOutcome(ctx, key, "REFUSED", "parked BTST call expired before the next session")
			continue
		}
		call.ForNextDay = false
		call.ReceivedAt = now // re-arm fresh, past the stale-age check
		res, err := svc.armTGSignal(ctx, call, now)
		if err != nil {
			log.Printf("[stratengine] next-day: parked call %s refused: %v", key, err)
			svc.publishTGOutcome(ctx, key, "REFUSED", "next-day arm: "+err.Error())
			continue
		}
		log.Printf("[stratengine] next-day: parked call %s armed (%s)", key, res)
	}
}
