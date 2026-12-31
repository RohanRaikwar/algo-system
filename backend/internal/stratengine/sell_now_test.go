package stratengine

import (
	"context"
	"strings"
	"testing"
	"time"

	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// "Sell now" on the dashboard for a trade of a Live (real-order) channel.

func liveChannel(svc *Service) {
	svc.orderExecutor.SetLiveChannels([]string{strategy.TelegramSignalName})
}

func sellNow(at time.Time) model.PositionCommand {
	return model.PositionCommand{Strategy: strategy.TelegramSignalName, Side: "CALL", FNOToken: "NFO:CE24500",
		Action: model.PositionExit, TS: at, LoggedIn: true}
}

func TestSellNowReal(t *testing.T) {
	ctx := context.Background()
	svc := pendHeld(t)
	liveChannel(svc)
	at := pendNow.Add(2 * time.Minute)
	svc.applyPositionCommand(ctx, cmdPayload(sellNow(at)), at)
	got := queued(svc)
	if len(got) != 1 || got[0].Action != strategy.ActionExit || got[0].FNOToken != "CE24500" || got[0].ExitLots != 0 || got[0].Reason != "MANUAL EXIT" {
		t.Fatalf("signals %+v", got)
	}
	// A second tap sells nothing more.
	svc.applyPositionCommand(ctx, cmdPayload(sellNow(at)), at)
	if again := queued(svc); len(again) != 0 {
		t.Fatalf("sold twice: %+v", again)
	}
}

func TestSellNowRealSurvivesCrash(t *testing.T) {
	ctx := context.Background()
	a := pendHeld(t)
	liveChannel(a)
	at := pendNow.Add(2 * time.Minute)
	a.applyPositionCommand(ctx, cmdPayload(sellNow(at)), at)
	if len(queued(a)) != 1 {
		t.Fatal("not sold")
	}
	b := pendService(t, a, pendNow.Add(5*time.Minute))
	got := queued(b)
	if len(got) != 1 || got[0].Action != strategy.ActionExit || got[0].Reason != "MANUAL EXIT" {
		t.Fatalf("not sent again: %+v", got)
	}
	b.executeAndPersist(ctx, got[0])
	if n := pendingCount(t, b); n != 0 {
		t.Fatalf("%d pending exits after the close", n)
	}
}

func TestSellNowRealRefused(t *testing.T) {
	at := pendNow.Add(2 * time.Minute)
	closed := time.Date(2026, 10, 27, 15, 45, 0, 0, pendNow.Location())
	cases := map[string]struct {
		edit func(*model.PositionCommand)
		now  time.Time
		want string
	}{
		"no login":       {func(c *model.PositionCommand) { c.LoggedIn = false }, at, "login"},
		"no contract":    {func(c *model.PositionCommand) { c.FNOToken = "" }, at, "contract"},
		"other contract": {func(c *model.PositionCommand) { c.FNOToken = "NFO:CE24600" }, at, "no open"},
		"other side":     {func(c *model.PositionCommand) { c.Side = "PUT" }, at, "no open"},
		"stale":          {func(c *model.PositionCommand) { c.TS = at.Add(-time.Minute) }, at, "stale"},
		"market closed":  {func(c *model.PositionCommand) { c.TS = closed }, closed, "closed"},
		"levels":         {func(c *model.PositionCommand) { c.Action, c.FNOSL = model.PositionSetLevels, 11000 }, at, "real orders"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc := pendHeld(t)
			liveChannel(svc)
			cmd := sellNow(at)
			tc.edit(&cmd)
			sig, err := svc.positionCommand(cmdPayload(cmd), tc.now)
			if sig != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("sig %+v err %v", sig, err)
			}
			if svc.tgByName(strategy.TelegramSignalName).Position() == nil {
				t.Fatal("trade forgotten")
			}
		})
	}
}

// The dashboard names the quantity and says whether it is real money.
func TestLiveOrderQty(t *testing.T) {
	svc := pendHeld(t)
	liveChannel(svc)
	p := liveOrderPayload{StrategyName: strategy.TelegramSignalName, Side: strategy.SideCall, FNOToken: "CE24500"}
	svc.addPositionLevels(&p)
	rec, _ := svc.orderExecutor.GetEntryOrder(strategy.TelegramSignalName, model.SideCall)
	if !p.Real || p.RealEntry || p.Qty != rec.Quantity || p.Qty <= 0 {
		t.Fatalf("payload %+v, held %d", p, rec.Quantity)
	}
}
