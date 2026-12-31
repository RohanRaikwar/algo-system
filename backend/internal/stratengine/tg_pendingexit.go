package stratengine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/orderexec"
	"trading-systemv1/internal/strategy"
)

// Pending exits. The strategy forgets a trade as soon as it makes the exit
// signal; the order runs later, after two queues. Until the executor has
// closed the position, the saved trade (saveTGPosition) and the caller's
// exit (model.TGPendingExitsKey) stay in Redis, so a restart in between
// sends the exit again. Selling twice is the executor's to prevent
// (orderexec.checkRestoredExit). Buys are never sent again here.

// pendingExitAlertAfter is how long a caller's exit may stay open before
// the operator is told.
const pendingExitAlertAfter = 3 * time.Minute

// tgExit is an exit of a Telegram trade the executor has not finished.
type tgExit struct {
	Strategy string             `json:"strategy"`
	Side     model.PositionSide `json:"side"`
	// EntryID is the ClientOrderID of the BUY it closes: a later purchase
	// of the same call is another trade. "" while that BUY is still queued.
	EntryID  string           `json:"entry_id,omitempty"`
	At       time.Time        `json:"at"`
	FollowUp model.TGFollowUp `json:"follow_up"` // zero for exits on price

	ran bool // the executor has had it
}

func (x tgExit) field() string {
	return x.Strategy + "|" + string(x.Side) + "|" + x.EntryID
}

// closes reports whether rec is the position x closes.
func (x tgExit) closes(rec orderexec.OrderRecord) bool {
	if x.EntryID == "" {
		return rec.Timestamp.After(x.At)
	}
	return rec.ClientOrderID == x.EntryID
}

// manual reports an exit asked for on the dashboard, not by the caller.
func (x tgExit) manual() bool { return x.FollowUp.Text == manualExit && x.FollowUp.MsgID == 0 }

// by names who asked for the exit.
func (x tgExit) by() string {
	if x.manual() {
		return "on the dashboard"
	}
	return "by the caller"
}

func (svc *Service) now() time.Time {
	if svc.clock != nil {
		return svc.clock()
	}
	return time.Now()
}

// noteTGExit remembers an exit until the executor closed its position.
func (svc *Service) noteTGExit(name string, side model.PositionSide, f model.TGFollowUp, ran bool) tgExit {
	x := tgExit{Strategy: name, Side: side, At: time.Now(), FollowUp: f, ran: ran}
	if rec, ok := svc.orderExecutor.GetEntryOrder(name, side); ok {
		x.EntryID = rec.ClientOrderID
	}
	svc.tgExitsMu.Lock()
	defer svc.tgExitsMu.Unlock()
	if svc.tgExits == nil {
		svc.tgExits = make(map[string]tgExit)
	}
	if old, ok := svc.tgExits[x.field()]; ok {
		x.At, x.ran = old.At, old.ran || ran
		if old.FollowUp.Action != "" {
			x.FollowUp = old.FollowUp
		}
	}
	svc.tgExits[x.field()] = x
	if queued := (tgExit{Strategy: name, Side: side}).field(); ran && x.EntryID != "" {
		// Recorded while its BUY was still queued: the same exit.
		if old, ok := svc.tgExits[queued]; ok {
			old.ran = true
			svc.tgExits[queued] = old
		}
	}
	return x
}

func (svc *Service) tgExitOpen(x tgExit) bool {
	svc.tgExitsMu.Lock()
	defer svc.tgExitsMu.Unlock()
	_, ok := svc.tgExits[x.field()]
	return ok
}

// tgExitOpenOf reports whether an exit of strategy name is unfinished.
func (svc *Service) tgExitOpenOf(name string) bool {
	svc.tgExitsMu.Lock()
	defer svc.tgExitsMu.Unlock()
	for _, x := range svc.tgExits {
		if x.Strategy == name {
			return true
		}
	}
	return false
}

// sendTGExit sends the exit a caller's follow-up made and records it. The
// signal goes first: Redis never delays or blocks an exit. A crash between
// the two leaves the follow-up unread in its stream, so it is applied again.
func (svc *Service) sendTGExit(ctx context.Context, f model.TGFollowUp, sig strategy.Signal) {
	if f.Action == model.TGSafeBook {
		// Decided: the trade was in profit. Sent again after a restart it
		// is a plain exit, not a new look at the price.
		f.Action = model.TGExit
	}
	x := svc.noteTGExit(sig.StrategyName, sig.Side, f, false)
	svc.tfEngine.SendSignal(sig)
	svc.watchTGExit(x)
	if svc.redisWriter == nil {
		return
	}
	b, err := json.Marshal(x)
	if err != nil {
		log.Printf("[stratengine] pending exit %s: %v", x.field(), err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	pipe := svc.redisWriter.Client().TxPipeline()
	pipe.HSet(ctx, model.TGPendingExitsKey, x.field(), b)
	pipe.Expire(ctx, model.TGPendingExitsKey, 24*time.Hour)
	if _, err := pipe.Exec(ctx); err != nil {
		log.Printf("[stratengine] ⚠️  pending exit %s not saved (%v): exit sent, a crash now would lose it", x.field(), err)
		return
	}
	if !svc.tgExitOpen(x) { // closed before the record landed
		svc.dropPendingExit(x.field())
	}
}

// watchTGExit alerts once when a caller's exit is still not done.
func (svc *Service) watchTGExit(x tgExit) {
	time.AfterFunc(pendingExitAlertAfter, func() {
		if svc.tgExitOpen(x) {
			svc.operatorAlert(fmt.Sprintf("PENDING EXIT: %s %s asked for %s %s ago is not done — check the position",
				x.Strategy, x.Side, x.by(), pendingExitAlertAfter))
		}
	})
}

func (svc *Service) dropPendingExit(field string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := svc.redisWriter.Client().HDel(ctx, model.TGPendingExitsKey, field).Err(); err != nil {
		log.Printf("[stratengine] pending exit %s not removed: %v", field, err)
	}
}

// settleTGExits clears the exits whose position the executor has closed:
// first the executor's state is saved, then the saved trade and the pending
// exit go. If that save fails they stay for the next call.
func (svc *Service) settleTGExits(ctx context.Context) {
	if svc.redisWriter == nil {
		return
	}
	svc.tgExitsMu.Lock()
	var done []tgExit
	for _, x := range svc.tgExits {
		if !x.ran {
			continue
		}
		if rec, ok := svc.orderExecutor.GetEntryOrder(x.Strategy, x.Side); !ok || !x.closes(rec) {
			done = append(done, x)
		}
	}
	svc.tgExitsMu.Unlock()
	if len(done) == 0 {
		return
	}
	if err := svc.persistExecutor(ctx); err != nil {
		log.Printf("[stratengine] closed Telegram trades kept in Redis: %v", err)
		return
	}
	for _, x := range done {
		svc.tgExitsMu.Lock()
		delete(svc.tgExits, x.field())
		svc.tgExitsMu.Unlock()
		svc.saveTGPosition(ctx, x.Strategy)
		if x.FollowUp.Action != "" {
			svc.dropPendingExit(x.field())
		}
	}
}

// resumePendingExits sends the caller's exits of tg that a restart
// interrupted. Call it after tg's trade was restored.
func (svc *Service) resumePendingExits(ctx context.Context, tg *strategy.TelegramSignal, now time.Time) {
	if svc.redisWriter == nil || svc.tfEngine == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	saved, err := svc.redisWriter.Client().HGetAll(rctx, model.TGPendingExitsKey).Result()
	cancel()
	if err != nil {
		log.Printf("[stratengine] ⚠️  pending exits unreadable: %v", err)
		return
	}
	for field, raw := range saved {
		var x tgExit
		if err := json.Unmarshal([]byte(raw), &x); err != nil {
			log.Printf("[stratengine] bad pending exit %s: %v", field, err)
			svc.dropPendingExit(field)
			continue
		}
		if x.Strategy != tg.Name() {
			continue
		}
		rec, held := svc.orderExecutor.GetEntryOrder(x.Strategy, x.Side)
		if !held || !x.closes(rec) {
			svc.dropPendingExit(field) // it was done
			continue
		}
		if !x.FollowUp.ReceivedAt.IsZero() && !sameISTDay(x.FollowUp.ReceivedAt, now) {
			svc.dropPendingExit(field)
			svc.operatorAlert(fmt.Sprintf("PENDING EXIT of an earlier day not sent: %s %s %s is still held — check it", x.Strategy, x.Side, rec.Symbol))
			continue
		}
		if !markethours.IsMarketOpen(now) {
			svc.operatorAlert(fmt.Sprintf("PENDING EXIT not sent, market closed: %s %s %s is still held — check it", x.Strategy, x.Side, rec.Symbol))
			continue
		}
		if rec.ExitOrderID != "" {
			svc.watchTGExit(svc.noteTGExit(x.Strategy, x.Side, x.FollowUp, true))
			log.Printf("[stratengine] pending exit %s: SELL %s is at the broker, following it", field, rec.ExitOrderID)
			continue
		}
		var sig *strategy.Signal
		if x.manual() {
			sig = tg.ExitRequested(x.Side, "", manualExit)
		} else {
			sig, _, err = tg.FollowUp(x.FollowUp)
		}
		if err != nil || sig == nil {
			svc.operatorAlert(fmt.Sprintf("PENDING EXIT not sent: %s %s %s is still held (%v) — close it by hand", x.Strategy, x.Side, rec.Symbol, err))
			continue
		}
		log.Printf("[stratengine] ▶️ sending the exit asked for %s of %s again (message %s, interrupted by a restart): %s", x.by(), x.Strategy, x.FollowUp.Key(), rec.Symbol)
		if n := x.field(); n != field { // cannot differ; keep one record
			svc.dropPendingExit(field)
		}
		svc.sendTGExit(ctx, x.FollowUp, *sig)
	}
}
