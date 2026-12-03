package orderexec

import (
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

// A Telegram trade's exchange stop rests at the strategy's stop, moves up
// with it (never down), switches to a LIMIT at the target near it and back
// to the (latest) stop when the price falls away.
func TestLevels_StopAtSLMovesAndSwitchesToTarget(t *testing.T) {
	old := switchMinGap
	switchMinGap = 0
	t.Cleanup(func() { switchMinGap = old })
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := stopExecutor(t, f)
	buy := realSig(model.ActionBuy)
	buy.StopPaise, buy.TargetPaise = 8500, 12000
	oe.ExecuteSignal(buy)

	st := f.placedStops()
	if len(st) != 1 || st[0]["triggerprice"] != "85.00" || st[0]["price"] != "84.50" {
		t.Fatalf("stop placed %v", st)
	}
	n := len(f.modifies())
	oe.MoveStop(buy, 9500)
	m := f.modifies()
	if len(m) != n+1 || m[n]["ordertype"] != "STOPLOSS_LIMIT" || m[n]["triggerprice"] != "95.00" || m[n]["price"] != "94.50" {
		t.Fatalf("move stop %v", m)
	}
	oe.MoveStop(buy, 9400) // never down
	if len(f.modifies()) != n+1 {
		t.Fatal("stop lowered")
	}

	inTarget := func(want bool) func() bool {
		return func() bool { e, _ := entryFor(oe, buy); return e.TargetMode == want }
	}
	oe.UpdateLTP(model.Tick{Token: "111", Price: 11850}) // within ₹2 of 120
	waitUntil(t, "switch to target", inTarget(true))
	m = f.modifies()
	if last := m[len(m)-1]; last["ordertype"] != "LIMIT" || last["price"] != "120.00" {
		t.Fatalf("target order %v", last)
	}
	k := len(m)
	oe.MoveStop(buy, 9600) // kept for the switch back, no modify now
	if len(f.modifies()) != k {
		t.Fatal("stop modified while the order is the target")
	}
	oe.UpdateLTP(model.Tick{Token: "111", Price: 11800}) // inside the hysteresis: stays
	time.Sleep(20 * time.Millisecond)
	if len(f.modifies()) != k {
		t.Fatal("switched back inside the hysteresis")
	}
	oe.UpdateLTP(model.Tick{Token: "111", Price: 11650}) // ₹3.50 below: back to the stop
	waitUntil(t, "switch back to stop", inTarget(false))
	m = f.modifies()
	if last := m[len(m)-1]; last["ordertype"] != "STOPLOSS_LIMIT" || last["triggerprice"] != "96.00" {
		t.Fatalf("back to stop %v", last)
	}
}

// A stop trailed to the entry or above it (ladder after T1) moves the
// exchange stop up there, never back to the configured distance below the
// entry; the switch back from the target returns to that stop too.
func TestLevels_StopTrailedToEntryOrAboveStaysUp(t *testing.T) {
	old := switchMinGap
	switchMinGap = 0
	t.Cleanup(func() { switchMinGap = old })
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := stopExecutor(t, f)
	buy := realSig(model.ActionBuy)
	buy.StopPaise, buy.TargetPaise = 9000, 12000
	oe.ExecuteSignal(buy)
	oe.UpdateLTP(model.Tick{Token: "111", Price: 10800})

	n := len(f.modifies())
	oe.MoveStop(buy, 10000) // breakeven
	m := f.modifies()
	if len(m) != n+1 || m[n]["triggerprice"] != "100.00" {
		t.Fatalf("stop to entry: %v", m)
	}
	oe.MoveStop(buy, 10500) // above entry
	m = f.modifies()
	if len(m) != n+2 || m[n+1]["triggerprice"] != "105.00" {
		t.Fatalf("stop above entry: %v", m)
	}

	inTarget := func(want bool) func() bool {
		return func() bool { e, _ := entryFor(oe, buy); return e.TargetMode == want }
	}
	oe.UpdateLTP(model.Tick{Token: "111", Price: 11850})
	waitUntil(t, "switch to target", inTarget(true))
	oe.UpdateLTP(model.Tick{Token: "111", Price: 11650})
	waitUntil(t, "switch back to stop", inTarget(false))
	m = f.modifies()
	if last := m[len(m)-1]; last["ordertype"] != "STOPLOSS_LIMIT" || last["triggerprice"] != "105.00" {
		t.Fatalf("back to stop %v", last)
	}
}

// Without levels the stop keeps the configured distance and nothing
// switches.
func TestLevels_DefaultsWithoutLevels(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := stopExecutor(t, f)
	oe.ExecuteSignal(realSig(model.ActionBuy))
	want, _ := gttStopLossPaise(10000, oe.cfg.FNOStopLossPaise, oe.tickPaise())
	if st := f.placedStops(); len(st) != 1 || st[0]["triggerprice"] != paiseToRupees(want) {
		t.Fatalf("stop %v, want trigger %s", st, paiseToRupees(want))
	}
	n := len(f.modifies())
	oe.UpdateLTP(model.Tick{Token: "111", Price: 99999})
	time.Sleep(20 * time.Millisecond)
	if len(f.modifies()) != n {
		t.Fatal("switched without a target")
	}
}

// A target exit on a jump (no earlier switch) never sells at market: the
// order rests as a LIMIT at the target, falls back to the stop when the
// price falls away, returns near the target, and its fill closes the
// position at the target. A caller exit still sells at market.
func TestLevels_TargetExitRestsAtTarget(t *testing.T) {
	old := switchMinGap
	switchMinGap = 0
	t.Cleanup(func() { switchMinGap = old })
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := stopExecutor(t, f)
	var sells []int64
	oe.SetFillListener(func(r FillReport) {
		if r.Direction == "SELL" {
			sells = append(sells, r.FillPricePaise)
		}
	})
	buy := realSig(model.ActionBuy)
	buy.StopPaise, buy.TargetPaise = 8500, 13000
	oe.ExecuteSignal(buy)
	placed := f.placedCount()

	oe.UpdateLTP(model.Tick{Token: "111", Price: 11800})
	exit := realSig(model.ActionExit)
	exit.ExitAtPaise, exit.ExitKind = 12000, "target"
	oe.ExecuteSignal(exit)
	m := f.modifies()
	if last := m[len(m)-1]; last["ordertype"] != "LIMIT" || last["price"] != "120.00" {
		t.Fatalf("target exit modify %v", last)
	}
	e, ok := entryFor(oe, buy)
	if !ok || !e.TargetMode || e.ExitOrderID != "" || f.placedCount() != placed || len(sells) != 0 {
		t.Fatalf("after target exit: entry %+v ok=%v placed %d→%d sells %v", e, ok, placed, f.placedCount(), sells)
	}

	inTarget := func(want bool) func() bool {
		return func() bool { e, _ := entryFor(oe, buy); return e.TargetMode == want }
	}
	oe.UpdateLTP(model.Tick{Token: "111", Price: 11650}) // ₹3.50 below: back to the stop
	waitUntil(t, "back to stop", inTarget(false))
	if last := f.modifies()[len(f.modifies())-1]; last["ordertype"] != "STOPLOSS_LIMIT" || last["triggerprice"] != "85.00" {
		t.Fatalf("back to stop %v", last)
	}
	oe.UpdateLTP(model.Tick{Token: "111", Price: 11850}) // near again: target
	waitUntil(t, "target again", inTarget(true))

	// The exchange fills it at the target.
	e, _ = entryFor(oe, buy)
	f.setRow(map[string]any{"orderid": e.SLOrderID, "orderstatus": "complete", "averageprice": 120.0, "filledshares": "75"})
	oe.SweepProtection()
	if _, ok := entryFor(oe, buy); ok || len(sells) != 1 || sells[0] != 12000 {
		t.Fatalf("after fill: open=%v sells %v", ok, sells)
	}
}

// A caller exit (no level) while the order rests at the target sells at
// market at once, as before.
func TestLevels_CallerExitOverridesTarget(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := stopExecutor(t, f)
	oe.cfg.ExitModifiesStop = true
	buy := realSig(model.ActionBuy)
	buy.StopPaise, buy.TargetPaise = 8500, 13000
	oe.ExecuteSignal(buy)
	oe.UpdateLTP(model.Tick{Token: "111", Price: 11800})
	tgt := realSig(model.ActionExit)
	tgt.ExitAtPaise, tgt.ExitKind = 12000, "target"
	oe.ExecuteSignal(tgt)
	oe.ExecuteSignal(realSig(model.ActionExit))
	m := f.modifies()
	if last := m[len(m)-1]; last["ordertype"] != "LIMIT" || last["price"] != "117.90" {
		t.Fatalf("caller exit: want a marketable SELL at 117.90, got %v", last)
	}
	if e, _ := entryFor(oe, buy); e.ExitOrderID == "" {
		t.Fatalf("caller exit not sent: %+v", e)
	}
}

// An entry filled below the call's entry lowers the resting stop once,
// right after the fill; MoveStop still never lowers it.
func TestLevels_LowerStopAfterFill(t *testing.T) {
	f := &fakeAPI{autoStatus: "complete", autoAvg: 100.0}
	oe := stopExecutor(t, f)
	buy := realSig(model.ActionBuy)
	buy.StopPaise = 9000
	oe.ExecuteSignal(buy)
	if st := f.placedStops(); len(st) != 1 || st[0]["triggerprice"] != "90.00" {
		t.Fatalf("stop placed %v", st)
	}
	n := len(f.modifies())
	oe.MoveStop(buy, 8600) // never down
	if len(f.modifies()) != n {
		t.Fatal("MoveStop lowered the stop")
	}
	oe.LowerStopAfterFill(buy, 8600)
	m := f.modifies()
	if len(m) != n+1 || m[n]["ordertype"] != "STOPLOSS_LIMIT" || m[n]["triggerprice"] != "86.00" || m[n]["price"] != "85.50" {
		t.Fatalf("lowered stop %v", m)
	}
	oe.LowerStopAfterFill(buy, 8400) // once only
	if len(f.modifies()) != n+1 {
		t.Fatal("stop lowered twice")
	}
	rec, _ := oe.entry(oe.positionKey(buy))
	if rec.StopPaise != 8600 || !rec.StopLowered {
		t.Fatalf("record %+v", rec)
	}
}

// Two real positions on one contract keep their own target switch: the
// second never replaces the first, and a tick near both targets makes
// both due.
func TestLevels_WatchPerPositionOnSameToken(t *testing.T) {
	oe := stopExecutor(t, &fakeAPI{})
	a := OrderRecord{Real: true, SLOrderID: "S1", TargetPaise: 12000, Token: "111"}
	b := OrderRecord{Real: true, SLOrderID: "S2", TargetPaise: 12100, Token: "111"}
	oe.watchLevels("A|CALL", a)
	oe.watchLevels("B|CALL", b)
	oe.mu.RLock()
	n := len(oe.watch)
	oe.mu.RUnlock()
	if n != 2 {
		t.Fatalf("watches %d, want 2", n)
	}
	oe.unwatchLevels("A|CALL")
	oe.mu.RLock()
	_, okA := oe.watch["A|CALL"]
	_, okB := oe.watch["B|CALL"]
	oe.mu.RUnlock()
	if okA || !okB {
		t.Fatalf("after unwatch A: A=%v B=%v", okA, okB)
	}
}
