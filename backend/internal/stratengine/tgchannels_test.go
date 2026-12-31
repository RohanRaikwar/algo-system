package stratengine

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// Dashboard channel edits apply live: a new channel gets its own
// registered strategy, wait-for-Active follows the setting, a paused
// channel takes no new call, and a removed one keeps its strategy.
func TestApplyTGChannels(t *testing.T) {
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST) // Tuesday
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.tfEngine = strategy.NewTFEngine(8)
	ctx := context.Background()

	svc.applyTGChannels(ctx, []model.TGChannel{{ChatID: 1, Strategy: "TG_HIMANSHU", WaitActive: true}}, false)
	s := svc.tgForChat(1)
	if s == nil || s.Name() != "TG_HIMANSHU" || !s.WaitsActive() {
		t.Fatalf("chat 1 → %v", s)
	}
	if svc.tgForChat(2).Name() != strategy.TelegramSignalName {
		t.Fatal("unlisted chat not on TELEGRAM_SIGNAL")
	}
	if res, err := svc.armTGSignal(ctx, tgCall(now), now); err != nil || res != strategy.TGArmed || len(s.Arms()) != 1 {
		t.Fatalf("arm on the new channel: %s %v", res, err)
	}

	// Same strategy, now buy on price and paused: no new call.
	svc.applyTGChannels(ctx, []model.TGChannel{{ChatID: 1, Strategy: "TG_HIMANSHU", Paused: true}}, false)
	if svc.tgForChat(1) != s || s.WaitsActive() {
		t.Fatal("strategy replaced or wait-for-Active not switched off")
	}
	call := tgCall(now)
	call.MsgID = 3
	if _, err := svc.armTGSignal(ctx, call, now); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("paused channel armed: %v", err)
	}

	// Removed: routing falls back, the strategy (and its waiting call) stays.
	svc.applyTGChannels(ctx, nil, false)
	if svc.tgForChat(1).Name() != strategy.TelegramSignalName || svc.tgByName("TG_HIMANSHU") != s || len(s.Arms()) != 1 {
		t.Fatal("removed channel lost its strategy")
	}
	if n := len(svc.tgAll()); n != 2 {
		t.Fatalf("%d strategies, want 2", n)
	}
}

// A call's contract is in use while any Telegram call waits on it or a
// trade holds it.
func TestTGUsesToken(t *testing.T) {
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.tfEngine = strategy.NewTFEngine(8)
	svc.applyTGChannels(context.Background(), []model.TGChannel{{ChatID: 1, Strategy: "TG_A", WaitActive: true}}, false)
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST)
	if _, err := svc.armTGSignal(context.Background(), tgCall(now), now); err != nil {
		t.Fatal(err)
	}
	tok := svc.tgForChat(1).Arms()[0].FNOToken
	if !svc.tgUsesToken(tok) || svc.tgUsesToken("999999") {
		t.Fatalf("in use: %v / other %v", svc.tgUsesToken(tok), svc.tgUsesToken("999999"))
	}
}

// With TGConfirmAll a channel saved without wait-for-Active still waits
// for the caller's confirmation.
func TestApplyTGChannelsConfirmAll(t *testing.T) {
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.tfEngine = strategy.NewTFEngine(8)
	svc.cfg.TGConfirmAll = true
	svc.applyTGChannels(context.Background(), []model.TGChannel{{ChatID: 1, Strategy: "TG_A"}}, false)
	if s := svc.tgForChat(1); s == nil || !s.WaitsActive() {
		t.Fatal("new channel buys on price with confirm-all")
	}
	svc.applyTGChannels(context.Background(), []model.TGChannel{{ChatID: 1, Strategy: "TG_A", WaitActive: false}}, false)
	if !svc.tgForChat(1).WaitsActive() {
		t.Fatal("toggle switched confirmation off")
	}
}

// With STRAT_TG_CONFIRM_ALL every channel waits for the caller, except a
// channel marked buy-on-price; a channel's own entry cap reaches its
// strategy.
func TestApplyTGChannelsBuyOnPrice(t *testing.T) {
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.tfEngine = strategy.NewTFEngine(8)
	svc.cfg.TGConfirmAll = true
	ctx := context.Background()
	svc.applyTGChannels(ctx, []model.TGChannel{
		{ChatID: 1, Strategy: "TG_A"},
		{ChatID: 2, Strategy: "TG_B", BuyOnPrice: true, EntryCapPaise: 1000},
	}, false)
	if !svc.tgForChat(1).WaitsActive() {
		t.Fatal("TG_A: CONFIRM_ALL not applied")
	}
	b := svc.tgForChat(2)
	if b.WaitsActive() || b.EntryCap() != 1000 {
		t.Fatalf("TG_B: wait %v cap %d", b.WaitsActive(), b.EntryCap())
	}
	// Switched back on the dashboard: waits again, index cap.
	svc.applyTGChannels(ctx, []model.TGChannel{{ChatID: 2, Strategy: "TG_B"}}, false)
	if !b.WaitsActive() || b.EntryCap() != 0 {
		t.Fatalf("TG_B back: wait %v cap %d", b.WaitsActive(), b.EntryCap())
	}
}

// A channel's trail switch reaches its strategy; STRAT_TG_TRAIL off wins.
func TestApplyTGChannelsTrail(t *testing.T) {
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.tfEngine = strategy.NewTFEngine(8)
	svc.cfg.TGTrail = true
	ctx := context.Background()
	svc.applyTGChannels(ctx, []model.TGChannel{
		{ChatID: 1, Strategy: "TG_A"},
		{ChatID: 2, Strategy: "TG_B", NoTrail: true},
	}, false)
	a, b := svc.tgForChat(1), svc.tgForChat(2)
	if !a.Trails() || b.Trails() {
		t.Fatalf("new: TG_A trail %v, TG_B trail %v", a.Trails(), b.Trails())
	}
	svc.applyTGChannels(ctx, []model.TGChannel{
		{ChatID: 1, Strategy: "TG_A", NoTrail: true},
		{ChatID: 2, Strategy: "TG_B"},
	}, false)
	if a.Trails() || !b.Trails() {
		t.Fatalf("switched: TG_A trail %v, TG_B trail %v", a.Trails(), b.Trails())
	}
	svc.cfg.TGTrail = false
	svc.applyTGChannels(ctx, []model.TGChannel{{ChatID: 2, Strategy: "TG_B"}}, false)
	if b.Trails() {
		t.Fatal("STRAT_TG_TRAIL off: TG_B still trails")
	}
}

// The channel's level switches reach its strategy live, and a call that
// lacks one is reported after it is armed.
func TestApplyTGChannelsNeedLevels(t *testing.T) {
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST)
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.tfEngine = strategy.NewTFEngine(8)
	var mu sync.Mutex
	var ev []string
	svc.tgOutcomeHook = func(_, event, detail string) {
		mu.Lock()
		ev = append(ev, event+" "+detail)
		mu.Unlock()
	}
	ctx := context.Background()
	svc.applyTGChannels(ctx, []model.TGChannel{{ChatID: 1, Strategy: "TG_A", BuyOnPrice: true, NeedSL: true}}, false)
	call := tgCall(now)
	call.SLDefault = true
	if _, err := svc.armTGSignal(ctx, call, now); err != nil {
		t.Fatal(err)
	}
	a := svc.tgForChat(1)
	if got := a.MissingLevels(call.Key()); got != "stop loss" {
		t.Fatalf("missing %q", got)
	}
	svc.applyTGChannels(ctx, []model.TGChannel{{ChatID: 1, Strategy: "TG_A", BuyOnPrice: true}}, false)
	if got := a.MissingLevels(call.Key()); got != "" {
		t.Fatalf("switched off: missing %q", got)
	}
	svc.applyTGChannels(ctx, []model.TGChannel{{ChatID: 1, Strategy: "TG_A", BuyOnPrice: true, NeedSL: true}}, false)
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		ok := slices.Contains(ev, "LEVELS_MISSING waiting for the caller's stop loss")
		mu.Unlock()
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not reported: %v", ev)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
