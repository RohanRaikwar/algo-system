package stratengine

import (
	"context"
	"testing"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// Lots saved on the dashboard size new trades of every channel, also of a
// waiting call; a payload without them, or with bad ones, changes nothing.
func TestApplyLots(t *testing.T) {
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST)
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}, lot: 65})
	if got := svc.lotsPerTrade(); got["NIFTY"] != 1 || got["SENSEX"] != 1 || got["BANKNIFTY"] != 1 {
		t.Fatalf("default %v, want 1 each", got)
	}
	call := tgCall(now)
	if _, err := svc.armTGSignal(context.Background(), call, now); err != nil {
		t.Fatal(err)
	}
	svc.applyTradingConfig([]byte(`{"killSwitch":false,"lots":{"NIFTY":2}}`))
	svc.applyTradingConfig([]byte(`{"killSwitch":false}`))
	svc.applyTradingConfig([]byte(`{"lots":{"NIFTY":0}}`))
	if got := svc.lotsPerTrade(); got["NIFTY"] != 2 || got["SENSEX"] != 1 {
		t.Fatalf("lots %v, want NIFTY 2", got)
	}
	buy := svc.tgByName(strategy.TelegramSignalName).OnTick(model.Tick{Exchange: "NFO", Token: "CE24500", Price: 12000, EventTS: now})
	if buy == nil || buy.Lots != 2 || buy.Qty != 130 {
		t.Fatalf("entry %+v, want 2 lots, 130", buy)
	}
	// A channel added later starts with the same lots.
	if c := svc.tgStrategyConfig(svc.cfg); c.LotsByIndex["NIFTY"] != 2 {
		t.Fatalf("new channel lots %v", c.LotsByIndex)
	}
}

type fakeLotsMaster struct{}

func (fakeLotsMaster) OptionExpiriesOn(name, _ string, _ time.Time) []time.Time {
	if name == "NIFTY" {
		return nil // not in the master
	}
	return []time.Time{time.Date(2026, 12, 31, 0, 0, 0, 0, markethours.IST), time.Date(2027, 1, 7, 0, 0, 0, 0, markethours.IST)}
}

func (fakeLotsMaster) LotSizeOn(_, _ string, exp time.Time) int64 {
	if exp.Year() == 2027 {
		return 25
	}
	return 20
}

// The dashboard shows the nearest expiry's lot size and the order limit in
// lots; both unknown stay 0.
func TestLotSettings(t *testing.T) {
	t.Setenv("INDEX_TOKEN", "NSE:99926000,BSE:99919000")
	svc, _ := tgService(&offlineFake{})
	at := func(h int) []model.LotSetting {
		return svc.lotSettings(fakeLotsMaster{}, time.Date(2026, 12, 31, h, 0, 0, 0, markethours.IST))
	}
	got := at(10)
	if len(got) != 2 || got[0] != (model.LotSetting{Index: "NIFTY", Lots: 1}) ||
		got[1] != (model.LotSetting{Index: "SENSEX", Lots: 1, LotSize: 20, Expiry: "2026-12-31", MaxLots: 50}) {
		t.Fatalf("on expiry day: %+v", got)
	}
	if got := at(16)[1]; got.LotSize != 25 || got.MaxLots != 40 {
		t.Fatalf("after the expiry: %+v", got)
	}
}
