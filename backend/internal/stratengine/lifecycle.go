package stratengine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"time"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// snapshotDebounce coalesces snapshot requests (after each order, each
// settled fill): at most one full snapshot per window. The executor's own
// state is written at once to its intent key (persistExecutor), so a
// crash inside the window loses nothing the executor needs.
const snapshotDebounce = 250 * time.Millisecond

// snapshotLoop persists strategy state to Redis periodically and, coalesced,
// on request (requestSnapshot).
func (svc *Service) snapshotLoop(ctx context.Context) {
	interval := time.Duration(svc.cfg.SnapshotIntervalS) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var due <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			svc.saveSnapshot(ctx)
		case <-svc.snapReq:
			if due == nil {
				due = time.After(snapshotDebounce)
			}
		case <-due:
			due = nil
			svc.saveSnapshot(ctx)
		}
	}
}

// requestSnapshot asks for a full snapshot within snapshotDebounce. Without
// the loop's channel (tests) it saves at once.
func (svc *Service) requestSnapshot(ctx context.Context) {
	if svc.snapReq == nil {
		svc.saveSnapshot(ctx)
		return
	}
	select {
	case svc.snapReq <- struct{}{}:
	default: // one already pending
	}
}

// executeAndPersist runs a signal through the order executor and asks for a
// snapshot. The executor persisted its own state (intent key) before any
// real order and on every settled change, so the full snapshot can wait.
func (svc *Service) executeAndPersist(ctx context.Context, sig strategy.Signal) {
	tgExit := sig.Action == strategy.ActionExit && sig.ExitLots == 0 && strategy.IsTelegramStrategy(sig.StrategyName)
	if tgExit {
		svc.noteTGExit(sig.StrategyName, sig.Side, model.TGFollowUp{}, true)
	}
	svc.orderExecutor.ExecuteSignal(sig)
	if tgExit {
		svc.settleTGExits(ctx)
	}
	svc.requestSnapshot(ctx)
}

// executorSnapshotKey is the Redis key of the executor-only snapshot.
func (svc *Service) executorSnapshotKey() string { return svc.cfg.SnapshotKey + ":executor" }

// persistExecutor writes only the order executor's state (a few KB) to its
// own key, stamped so restore can tell it from the full snapshot's copy.
// The executor calls it synchronously before every real order: it skips
// the strategy, P&L and portfolio marshal and the full snapshot's lock.
func (svc *Service) persistExecutor(ctx context.Context) error {
	svc.executorMu.Lock()
	defer svc.executorMu.Unlock()
	ts := time.Now().UnixNano()
	execSnap, err := svc.orderExecutor.Snapshot()
	if err != nil {
		return fmt.Errorf("order executor snapshot error: %w", err)
	}
	data, err := json.Marshal(map[string]json.RawMessage{
		"ts":             json.RawMessage(strconv.FormatInt(ts, 10)),
		"order_executor": execSnap,
	})
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := svc.redisWriter.Client().Set(cctx, svc.executorSnapshotKey(), data, 0).Err(); err != nil {
		return fmt.Errorf("executor snapshot write error: %w", err)
	}
	return nil
}

// saveSnapshot persists all strategy states to Redis.
func (svc *Service) saveSnapshot(ctx context.Context) {
	if err := svc.persistSnapshot(ctx); err != nil {
		log.Printf("[stratengine] %v", err)
		return
	}
	svc.settleTGExits(ctx) // exits whose clean-up failed while Redis was away
}

// persistSnapshot writes all strategy, P&L and executor state to Redis and
// reports whether the write landed. The executor calls it synchronously
// before every real order (see SetIntentPersister).
func (svc *Service) persistSnapshot(ctx context.Context) error {
	svc.snapshotMu.Lock()
	defer svc.snapshotMu.Unlock()
	snapshots := make(map[string]json.RawMessage, 4)

	// Snapshot P&L tracker state
	pnlSnap, err := svc.pnlTracker.Snapshot()
	if err != nil {
		log.Printf("[stratengine] PnL tracker snapshot error: %v", err)
	} else {
		snapshots["pnl_tracker"] = pnlSnap
	}

	// Snapshot order executor position state (open side, entry contract,
	// GTT IDs). ts is taken before it, so restore can compare it with the
	// executor-only key written by persistExecutor.
	snapshots["ts"] = json.RawMessage(strconv.FormatInt(time.Now().UnixNano(), 10))
	execSnap, err := svc.orderExecutor.Snapshot()
	if err != nil {
		log.Printf("[stratengine] order executor snapshot error: %v", err)
	} else {
		snapshots["order_executor"] = execSnap
	}

	// Snapshot portfolio state
	portSnap, err := svc.portfolio.Snapshot()
	if err != nil {
		log.Printf("[stratengine] portfolio snapshot error: %v", err)
	} else {
		snapshots["portfolio"] = portSnap
	}

	// Without the executor's state the snapshot can't record an order
	// intent; report that rather than write a snapshot missing it.
	if _, ok := snapshots["order_executor"]; !ok {
		return fmt.Errorf("snapshot has no order executor state")
	}

	combined, err := json.Marshal(snapshots)
	if err != nil {
		return fmt.Errorf("snapshot marshal error: %w", err)
	}

	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := svc.redisWriter.Client().Set(cctx, svc.cfg.SnapshotKey, combined, 0).Err(); err != nil {
		return fmt.Errorf("snapshot write error: %w", err)
	}
	return nil
}

// restoreAndWire restores state from the Redis snapshot and wires the
// executor's listeners around it. Order matters:
//   - alerts and fill corrections are wired BEFORE restore, so anything
//     startup settlement raises (e.g. a previous day's pending BUY kept open
//     without GTTs) reaches the notifier, not just the log;
//   - the save-on-change listener and the pre-order intent persister are
//     set AFTER restore: a save during restore would write a half-restored
//     snapshot (P&L not yet loaded) over the real one.
func (svc *Service) restoreAndWire(ctx context.Context) {
	svc.orderExecutor.SetFillListener(svc.onFill)
	svc.orderExecutor.SetEntryDropListener(svc.tgEntryDropped)
	svc.wireAlerts()
	svc.restoreState(ctx)
	svc.subscribeHeldContracts(ctx)
	svc.orderExecutor.SetStateListener(func() {
		if err := svc.persistExecutor(ctx); err != nil {
			log.Printf("[stratengine] %v", err)
		}
		svc.settleTGExits(ctx)
		svc.requestSnapshot(ctx)
	})
	svc.orderExecutor.SetIntentPersister(func() error { return svc.persistExecutor(ctx) })
}

// restoreState loads all strategy snapshots from Redis.
func (svc *Service) restoreState(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	data, err := svc.redisWriter.Client().Get(cctx, svc.cfg.SnapshotKey).Bytes()
	if err != nil {
		log.Printf("[stratengine] no snapshot found (cold start): %v", err)
		return
	}

	var snapshots map[string]json.RawMessage
	if err := json.Unmarshal(data, &snapshots); err != nil {
		log.Printf("[stratengine] snapshot unmarshal error: %v", err)
		return
	}

	// Restore P&L tracker state
	if pnlData, ok := snapshots["pnl_tracker"]; ok {
		if err := svc.pnlTracker.RestorePnL(pnlData); err != nil {
			log.Printf("[stratengine] PnL tracker restore error: %v", err)
		} else {
			log.Println("[stratengine] ✅ PnL tracker state restored")
		}
	}

	// The executor-only key wins when it is newer: it is written before
	// every real order and on every settled change.
	svc.preferNewerExecutorSnapshot(cctx, snapshots)

	// Restore order executor state before any exit can fire, so exits target
	// the contract that was actually bought.
	if execData, ok := snapshots["order_executor"]; ok {
		if err := svc.orderExecutor.Restore(execData); err != nil {
			log.Printf("[stratengine] order executor restore error: %v", err)
		} else {
			log.Println("[stratengine] ✅ order executor state restored")
			svc.orderExecutor.ResumeSettlement()
		}
	}

	// Restore portfolio state
	if portData, ok := snapshots["portfolio"]; ok {
		if err := svc.portfolio.RestorePositions(portData); err != nil {
			log.Printf("[stratengine] portfolio restore error: %v", err)
		} else {
			log.Println("[stratengine] ✅ portfolio state restored")
		}
	}

	svc.seedLiveOrdersFromStrategies()
}

// preferNewerExecutorSnapshot replaces the full snapshot's executor state
// with the executor-only key's when that one is newer. A full snapshot
// from before the stamp existed counts as oldest.
func (svc *Service) preferNewerExecutorSnapshot(ctx context.Context, snapshots map[string]json.RawMessage) {
	data, err := svc.redisWriter.Client().Get(ctx, svc.executorSnapshotKey()).Bytes()
	if err != nil {
		return
	}
	if d, ok := useExecutorKey(snapshots, data); ok {
		log.Printf("[stratengine] order executor state from the newer executor key (%s newer)", d)
	}
}

// useExecutorKey puts the executor-only snapshot data into snapshots when
// it is newer than the full snapshot's ts, and reports by how much.
func useExecutorKey(snapshots map[string]json.RawMessage, data []byte) (time.Duration, bool) {
	var ex map[string]json.RawMessage
	if json.Unmarshal(data, &ex) != nil || ex["order_executor"] == nil {
		return 0, false
	}
	exTS, _ := strconv.ParseInt(string(ex["ts"]), 10, 64)
	fullTS, _ := strconv.ParseInt(string(snapshots["ts"]), 10, 64)
	if exTS <= fullTS {
		return 0, false
	}
	snapshots["order_executor"] = ex["order_executor"]
	return time.Duration(exTS - fullTS), true
}

// publishPnLSummary publishes the current P&L summary to Redis for the
// gateway REST API (key: pnl:summary) and WS broadcast (channel: pub:pnl).
func (svc *Service) publishPnLSummary(ctx context.Context) {
	dailyStats := svc.pnlTracker.GetDailyStats()
	summary := map[string]interface{}{
		"realized_pnl":   svc.pnlTracker.GetRealizedPnL(),
		"total_trades":   dailyStats.TradeCount,
		"wins":           dailyStats.Wins,
		"losses":         dailyStats.Losses,
		"win_rate":       dailyStats.WinRate,
		"largest_win":    dailyStats.LargestWin,
		"largest_loss":   dailyStats.LargestLoss,
		"open_positions": svc.portfolio.PositionCount(),
		"total_exposure": svc.portfolio.TotalExposure(),
		"ts":             time.Now().UTC().Format(time.RFC3339Nano),
	}

	payload, err := json.Marshal(summary)
	if err != nil {
		log.Printf("[stratengine] P&L summary marshal error: %v", err)
		return
	}

	// Store for REST API
	svc.redisWriter.Client().Set(ctx, model.PnLKey, payload, 24*time.Hour)
	// Publish for WS broadcast
	svc.redisWriter.Client().Publish(ctx, model.PnLChannel, string(payload))
}

// buildStreams constructs Redis stream names for TF=60 (1m), TF=120 (2m), and TF=180 (3m) candles.
func (svc *Service) buildStreams(ctx context.Context) []string {
	tfs := []int{60, 120, 180}
	var streams []string

	for _, tf := range tfs {
		if len(svc.cfg.SubscribeTokenKeys) > 0 {
			for _, tk := range svc.cfg.SubscribeTokenKeys {
				streams = append(streams, "candle:"+strconv.Itoa(tf)+"s:"+tk)
			}
		} else {
			discovered := svc.redisReader.DiscoverTFStreams(ctx, []int{tf}, svc.cfg.SubscribeTokenKeys)
			streams = append(streams, discovered...)
		}
	}
	return streams
}

// startConsumer starts the Redis stream XREADGROUP consumer.
func (svc *Service) startConsumer(ctx context.Context) {
	if len(svc.streams) == 0 {
		return
	}
	go func() {
		if err := svc.redisReader.ConsumeTFCandles(ctx, svc.streams, svc.tfCandleCh); err != nil {
			log.Printf("[stratengine] consumer error: %v", err)
		}
	}()
}

// startPELReclaimer starts periodic reclamation of stale PEL messages.
func (svc *Service) startPELReclaimer(ctx context.Context) {
	if len(svc.streams) == 0 {
		return
	}
	go svc.redisReader.StartPELReclaimer(ctx, svc.streams,
		svc.cfg.ConsumerGroup, svc.cfg.ConsumerName,
		time.Duration(svc.cfg.PELIntervalS)*time.Second,
		svc.cfg.PELMinIdleMs, svc.tfCandleCh,
		func(count int) {
			log.Printf("[stratengine] reclaimed %d stale PEL messages", count)
		})
}

// shutdown saves final snapshot and closes connections.
func (svc *Service) shutdown() {
	log.Println("[stratengine] shutdown — saving final snapshot...")
	// Background exit retries and order follows must not send anything
	// after the final snapshot.
	if svc.orderExecutor != nil {
		svc.orderExecutor.Shutdown()
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	svc.saveSnapshot(shutCtx)
	svc.flushTGOutcomes(time.Second)

	svc.journal.Close()
	svc.closePNLLedger()
	svc.redisWriter.Close()
	svc.redisReader.Close()
	log.Println("[stratengine] shutdown complete.")
}

// ── Day-Only Position Policy ──

var ist = time.FixedZone("IST", 5*3600+30*60)

// clearStalePositions fires exit signals for any open position that was
// entered on a previous calendar day (IST). Called once at startup after
// snapshot restore so the engine starts each day with a clean slate.
// Positions from today are kept: a mid-session restart must not close them.
func (svc *Service) clearStalePositions() {
	svc.clearStalePositionsAt(time.Now())
}

func (svc *Service) clearStalePositionsAt(now time.Time) {
	today := now.In(ist).Format("2006-01-02")
	allSigs := svc.forceExitStaleStrategies(today, "STALE position from previous day — auto-closed on startup")
	for _, sig := range allSigs {
		log.Printf("[stratengine] clearing stale position: %s %s:%s", sig.Side, sig.Exchange, sig.Token)
		svc.tfEngine.SendSignal(sig)
	}
	if len(allSigs) > 0 {
		log.Printf("[stratengine] cleared %d stale positions (today=%s)", len(allSigs), today)
	}
}

// forceExitStaleStrategies would exit positions not from today (IST
// "2006-01-02"). The Telegram strategies clear their own stale calls on
// restore, so there is nothing to force here.
func (svc *Service) forceExitStaleStrategies(today, reason string) []strategy.Signal {
	return nil
}

// dailyResetLoop waits until 09:00:00 IST each day (just before market
// open at 09:15), then resets per-day counters on the PnL tracker
// (realized daily PnL, win/loss tallies, and the per-strategy daily PnL
// map used by the profit cap check).
//
// 09:00 IST chosen so yesterday's PnL stays visible from EOD (15:30) all
// the way through the overnight window (15:30 → 09:00) for review.
//
// Without this reset, a daemon running across days carries yesterday's
// daily PnL into today, which silently downgrades the first BUY of the
// new day to PAPER once yesterday hit the profit cap.
func (svc *Service) dailyResetLoop(ctx context.Context) {
	for {
		now := time.Now().In(ist)
		// Target: today 09:00:00 IST (or tomorrow's if already past).
		reset := time.Date(now.Year(), now.Month(), now.Day(), 9, 0, 0, 0, ist)
		if !now.Before(reset) {
			reset = reset.Add(24 * time.Hour)
		}
		wait := reset.Sub(now)
		log.Printf("[stratengine] daily PnL reset scheduled at %s (in %s)",
			reset.Format("2006-01-02 15:04:05"), wait.Round(time.Second))

		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
			svc.pnlTracker.ResetDaily()
			log.Println("[stratengine] 🌅 09:00 IST — pnlTracker daily counters reset (pre-market)")
			svc.refreshVolumeToken(ctx, time.Now()) // futures roll monthly
		}
	}
}

// ── EOD flatten: cut every open position at 15:29:30 IST ──
//
// F&O positions are not held overnight. The cut fires 30s before the 15:30
// close, early enough that market exits still fill — exits sent at the 15:30
// close itself are refused by the exchange.
const (
	eodCutHour, eodCutMin, eodCutSec = 15, 29, 30
	eodCloseHour, eodCloseMin        = 15, 30
)

// eodSweepDelay is how long after the strategy exits the executor is swept
// for any position no strategy closed (restored after a crash, or left by a
// failed exit). Kept short: only 30s remain to the close.
var eodSweepDelay = 5 * time.Second

// eodCutAt returns today's 15:29:30 IST on the IST calendar day of t.
func eodCutAt(t time.Time) time.Time {
	d := t.In(ist)
	return time.Date(d.Year(), d.Month(), d.Day(), eodCutHour, eodCutMin, eodCutSec, 0, ist)
}

// nextEODRun returns when the EOD flatten should next run. A start between
// the cut time and the market close runs it at once, so a restart in that
// window cannot skip the day's flatten.
func (svc *Service) nextEODRun(now time.Time) time.Time {
	now = now.In(ist)
	cut := eodCutAt(now)
	closeAt := time.Date(now.Year(), now.Month(), now.Day(), eodCloseHour, eodCloseMin, 0, 0, ist)
	switch {
	case now.Before(cut):
		return cut
	case now.Before(closeAt):
		return now
	default:
		return eodCutAt(now.AddDate(0, 0, 1))
	}
}

// eodAutoExitLoop runs the EOD flatten at 15:29:30 each day.
func (svc *Service) eodAutoExitLoop(ctx context.Context) {
	for {
		now := time.Now()
		next := svc.nextEODRun(now)
		wait := next.Sub(now)
		log.Printf("[stratengine] EOD flatten scheduled at %s (in %s)", next.In(ist).Format("2006-01-02 15:04:05"), wait.Round(time.Second))

		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		svc.runEODExit(ctx)
		if ctx.Err() != nil {
			return
		}

		// Past today's close before scheduling again.
		now = time.Now().In(ist)
		closeAt := time.Date(now.Year(), now.Month(), now.Day(), eodCloseHour, eodCloseMin, 0, 0, ist)
		if !sleepCtx(ctx, closeAt.Sub(now)) {
			return
		}
	}
}

// runEODExit flattens the book: every strategy's open positions first, then
// — after eodSweepDelay — any position the executor still holds that no
// strategy exited.
func (svc *Service) runEODExit(ctx context.Context) {
	reason := "EOD flatten at 15:29:30 IST"
	log.Printf("[stratengine] ⏰ %s triggered", reason)

	sigs := svc.forceExitAllStrategies(reason)
	for _, sig := range sigs {
		svc.tfEngine.SendSignal(sig)
	}
	if len(sigs) > 0 {
		log.Printf("[stratengine] EOD: closing %d strategy positions", len(sigs))
	} else {
		log.Println("[stratengine] EOD: no open strategy positions")
	}

	if !sleepCtx(ctx, eodSweepDelay) {
		return
	}
	if n := svc.exitExecutorEntries(ctx, reason+" (executor sweep)"); n > 0 {
		log.Printf("[stratengine] EOD: %d positions still held by the executor — exits dispatched", n)
	}
}

// forceExitAllStrategies collects every strategy's exit signals.
func (svc *Service) forceExitAllStrategies(reason string) []strategy.Signal {
	var sigs []strategy.Signal
	for _, tg := range svc.tgAll() {
		sigs = append(sigs, tg.ForceExitAll(reason)...)
	}
	return sigs
}

// exitExecutorEntries dispatches an exit for every position the executor
// holds that no exit is already working on, including ones no strategy knows
// about. Exits a strategy already queued are harmless duplicates: the
// executor finds the position closed, or its exit pending. Returns how many
// were dispatched.
func (svc *Service) exitExecutorEntries(ctx context.Context, reason string) int {
	n := 0
	for _, rec := range svc.orderExecutor.GetEntryOrders() {
		if rec.ExitOrderID != "" {
			continue
		}
		svc.dispatchOrder(ctx, strategy.Signal{
			StrategyName: rec.StrategyName,
			Side:         strategy.PositionSide(rec.PositionSide),
			Action:       strategy.ActionExit,
			Token:        rec.IndexToken,
			Exchange:     rec.IndexExchange,
			Reason:       reason,
			Leg:          rec.Leg, // a paper leg closes under its own key
			FNOToken:     rec.Token,
			Short:        rec.Short,
		})
		n++
	}
	return n
}

// sleepCtx waits for d, returning false if ctx ends first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
