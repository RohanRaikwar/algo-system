package stratengine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/orderexec"
	"trading-systemv1/internal/strategy"
)

var (
	fallingCloses = []int64{15200, 15100, 15000, 14900, 14800, 14700, 14600, 14500, 14450, 14400}
	risingCloses  = []int64{14000, 14050, 14100, 14150, 14200, 14250, 14300, 14350, 14400, 14450}
)

func TestReadTrend(t *testing.T) {
	for _, c := range []struct {
		name   string
		closes []int64
		want   pastTrend
	}{
		{"falling", fallingCloses, trendFalling},
		{"rising", risingCloses, trendRising},
		{"exactly 1% is flat", []int64{10000, 10050, 10100}, trendFlat},
		{"flat", []int64{10000, 10050, 9970}, trendFlat},
		// The user's chart, 22 Dec: up, four red candles, a base, a bounce.
		{"chart: falling from the top", []int64{10000, 10030, 11400, 11390, 10450, 9930}, trendFalling},
		{"chart: at the support", []int64{10000, 10030, 11400, 11390, 10450, 9930, 9290, 9270}, trendFalling},
		{"chart: up from the support", []int64{10000, 10030, 11400, 11390, 10450, 9930, 9290, 9270, 10690}, trendRising},
		{"chart: window starts at the top", []int64{11400, 11390, 10450, 9930, 9290, 9270, 10690}, trendRising},
		{"up, then a new low", []int64{11400, 9300, 9800, 9250}, trendFalling},
		{"one red candle after a bounce", []int64{11400, 9300, 10500, 10200}, trendFalling},
		{"small red candle keeps the rise", []int64{11400, 9300, 10500, 10450}, trendRising},
		{"small green candle keeps the fall", []int64{11400, 10500, 9300, 9350}, trendFalling},
		{"slow fall, each candle under 1%", []int64{10000, 9940, 9880, 9820}, trendFalling},
		{"#5847 at 10:56", []int64{14660, 13410, 14470, 15145, 13800, 14500, 15340, 14220, 14710, 14665}, trendRising},
		{"too few", []int64{10000, 9000}, trendUnknown},
		{"none", nil, trendUnknown},
		{"only the last 10 count", append([]int64{30000, 30000}, risingCloses...), trendRising},
	} {
		if got, _ := readTrend(c.closes); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestParseCloses(t *testing.T) {
	var res map[string]any
	if err := json.Unmarshal([]byte(`{"status":true,"data":[["2026-12-22T10:46:00+05:30",1,2,0.5,146.65,10],["bad"],["2026-12-22T10:47:00+05:30",1,2,0.5,143.85,10]]}`), &res); err != nil {
		t.Fatal(err)
	}
	if got := parseCloses(res); len(got) != 2 || got[0].C != 14665 || got[1].C != 14385 || got[1].Min != got[0].Min+1 {
		t.Fatalf("closes %v", got)
	}
	if _, err := candleAnswer(map[string]any{"status": false, "message": "x"}, nil); err == nil {
		t.Fatal("a status=false answer passed")
	}
}

// bars puts closes on the minutes ending at now's.
func bars(now time.Time, closes ...int64) []pastClose {
	out := make([]pastClose, len(closes))
	for i, c := range closes {
		out[i] = pastClose{now.Unix()/60 - int64(len(closes)-1-i), c}
	}
	return out
}

// pastService is a service with the past check on. Outcomes it reports are
// kept in the returned log.
func pastService(t *testing.T, waitActive bool, closes func() ([]int64, error)) (*Service, *strategy.TelegramSignal, *outcomeLog, time.Time) {
	t.Helper()
	// Inside market hours, whatever the clock says.
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST)
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	svc.cfg.TGPastCheck = true
	svc.tgCloses = func(string, string, time.Time) ([]pastClose, error) {
		c, err := closes()
		return bars(time.Now().Add(-time.Minute), c...), err // finished candles
	}
	svc.tfEngine = strategy.NewTFEngine(16)
	tg := strategy.NewTelegramSignal("", 65, strategy.TelegramSignalConfig{MaxPriceGapPct: 40, ArmFor: 90 * time.Minute, EntryCapPaise: 500, WaitActive: waitActive, CallTargets: true})
	svc.tgStrategies = []*strategy.TelegramSignal{tg}
	log := &outcomeLog{}
	svc.tgOutcomeHook = log.add
	return svc, tg, log, now
}

// outcomeLog collects reported outcomes ("EVENT detail").
type outcomeLog struct {
	mu sync.Mutex
	ev []string
}

func (l *outcomeLog) add(_, event, detail string) {
	l.mu.Lock()
	l.ev = append(l.ev, event+" "+detail)
	l.mu.Unlock()
}

// count is how many outcomes of event were reported.
func (l *outcomeLog) count(event string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, e := range l.ev {
		if strings.HasPrefix(e, event+" ") {
			n++
		}
	}
	return n
}

func (l *outcomeLog) wait(t *testing.T, event string, n int) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); l.count(event) < n; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %d× %s in %q", n, event, l.ev)
		}
	}
}

func pastTick(price int64, at time.Time) model.Tick {
	return model.Tick{Exchange: "NFO", Token: "CE24500", Price: price, EventTS: at}
}

func activeMsg(now time.Time, id int) model.TGFollowUp {
	return model.TGFollowUp{ChatID: 1, MsgID: id, ReplyToMsgID: 2, Action: model.TGActivate, ReceivedAt: now}
}

// Buy on price: the first price in range buys, whatever the candles say.
// Falling candles only add a warning.
func TestFallingOnlyWarnsBuyOnPrice(t *testing.T) {
	for _, c := range []struct {
		name   string
		closes []int64
		err    error
		event  string
	}{
		{"falling", fallingCloses, nil, tgPastFalling},
		{"rising", risingCloses, nil, tgPastCheck},
		{"api down", nil, errors.New("timeout"), tgPastCheck},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, tg, log, now := pastService(t, false, func() ([]int64, error) { return c.closes, c.err })
			if _, err := svc.armTGSignal(context.Background(), tgCall(now), now); err != nil {
				t.Fatal(err)
			}
			log.wait(t, c.event, 1)
			if sig := tg.OnTick(pastTick(12100, now)); sig == nil || sig.Action != strategy.ActionBuy {
				t.Fatalf("not bought: %+v", sig)
			}
		})
	}
}

// Wait for Active: the caller's Active buys at once on falling candles too,
// with one warning about it.
func TestFallingOnlyWarnsOnActive(t *testing.T) {
	svc, tg, log, now := pastService(t, true, func() ([]int64, error) { return fallingCloses, nil })
	ctx := context.Background()
	if _, err := svc.armTGSignal(ctx, tgCall(now), now); err != nil {
		t.Fatal(err)
	}
	log.wait(t, tgPastFalling, 1)
	if tg.OnTick(pastTick(12100, now)) != nil || tg.Position() != nil {
		t.Fatal("bought without the caller's Active")
	}
	svc.applyTGFollowUp(ctx, activeMsg(now, 3), now)
	if tg.Position() == nil {
		t.Fatal("falling candles blocked the Active")
	}
	log.wait(t, tgPastFalling, 2)
}

// The buy never waits for the candles, however slow the broker is.
func TestBuyDoesNotWaitForCandles(t *testing.T) {
	for _, waitActive := range []bool{false, true} {
		gate := make(chan struct{})
		svc, tg, log, now := pastService(t, waitActive, func() ([]int64, error) { <-gate; return fallingCloses, nil })
		if _, err := svc.armTGSignal(context.Background(), tgCall(now), now); err != nil {
			t.Fatal(err)
		}
		if waitActive {
			tg.OnTick(pastTick(12000, now))
			svc.applyTGFollowUp(context.Background(), activeMsg(now, 3), now)
		} else {
			tg.OnTick(pastTick(12100, now))
		}
		if tg.Position() == nil {
			t.Fatalf("waitActive=%v: the buy waited for the candles", waitActive)
		}
		if log.count(tgPastFalling)+log.count(tgPastCheck) != 0 {
			t.Fatal("checked before the candles came")
		}
		close(gate)
	}
}

// Our price above the limit when the caller says Active: still no buy.
func TestActiveAboveLimitNotBought(t *testing.T) {
	svc, tg, _, now := pastService(t, true, func() ([]int64, error) { return risingCloses, nil })
	if _, err := svc.armTGSignal(context.Background(), tgCall(now), now); err != nil {
		t.Fatal(err)
	}
	tg.OnTick(pastTick(12600, now)) // limit 125
	svc.applyTGFollowUp(context.Background(), activeMsg(now, 3), now)
	if tg.Position() != nil {
		t.Fatal("bought above the limit")
	}
}

func TestPastCheckOff(t *testing.T) {
	svc, _, log, now := pastService(t, false, func() ([]int64, error) { t.Error("candles read"); return nil, nil })
	svc.cfg.TGPastCheck = false
	if _, err := svc.armTGSignal(context.Background(), tgCall(now), now); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if log.count(tgPastCheck) != 0 {
		t.Fatal("checked with the setting off")
	}
}

// 22 Dec LIVELONG HARI #194690: NIFTY 25350 CE, range 60-63, stop 45,
// target 75, on a buy-on-price channel. The option had run from 20 to
// 69.55, then dipped to 61.55 inside the minute of the call: bought there
// at once, limit 67 (middle 62 + 5), and not called falling.
func TestReplay194690(t *testing.T) {
	real := []int64{2000, 1955, 1970, 2690, 3365, 3035, 3165, 4065, 5020, 6955}
	svc, tg, log, now := pastService(t, false, func() ([]int64, error) { return real, nil })
	svc.legResolver = &offlineFake{known: map[int64]bool{25350: true}}
	call := model.TGSignal{ChatID: 1, MsgID: 194690, Underlying: "NIFTY", Strike: 25350, OptionType: "CE",
		TriggerPaise: 6000, EntryHighPaise: 6300, SLPaise: 4500, Targets: []int64{7500}, ReceivedAt: now}
	if _, err := svc.armTGSignal(context.Background(), call, now); err != nil {
		t.Fatal(err)
	}
	log.wait(t, tgPastCheck, 1)
	svc.pastBook.tick("NFO:CE25350", 6155, time.Now())
	sig := tg.OnTick(model.Tick{Exchange: "NFO", Token: "CE25350", Price: 6155, EventTS: now.Add(12 * time.Second)})
	if sig == nil || sig.EntryLimitPaise != 6700 || sig.StopPaise != 4500 || sig.TargetPaise != 7500 {
		t.Fatalf("signal %+v", sig)
	}
	if tr, d := svc.pastRead("NFO", "CE25350"); tr != trendRising || log.count(tgPastFalling) != 0 {
		t.Fatalf("read as %s: %s", tr, d)
	}
}

// An entry that filled just as it was withdrawn is remembered until its
// sale, and never booked on a newer call's trade.
func TestTGLateFillOfWithdrawnEntry(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 56, 0, 0, markethours.IST)
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	name := svc.tgStrategies[0].Name()
	sig := model.Signal{StrategyName: name, Side: model.SideCall, CallKey: tgCall(now).Key(), FNOSymbol: "X"}
	svc.tgFilled(orderexec.FillReport{Signal: sig, Direction: "BUY", FillPricePaise: 12000, Qty: 65, Real: true})
	if _, ok := svc.tgLateFills.Load(sig.CallKey); !ok {
		t.Fatal("late fill not remembered")
	}
	svc.tgFilled(orderexec.FillReport{Signal: sig, Direction: "SELL", FillPricePaise: 12100, Qty: 65, Real: true})
	if _, ok := svc.tgLateFills.Load(sig.CallKey); ok {
		t.Fatal("late fill still open after its sale")
	}
}

// Angel's rate limit is retried inside the time budget; other errors and a
// spent budget are not.
func TestCandleRateLimitRetried(t *testing.T) {
	defer func(d time.Duration) { candleGap = d }(candleGap)
	candleGap = 5 * time.Millisecond
	limited := errors.New("Angel One API rate limit: Access denied because of exceeding access rate")
	ok := map[string]any{"status": true, "data": []any{[]any{"2026-12-22T10:46:00+05:30", 1.0, 1.0, 1.0, 146.65, 1.0}}}

	var p candlePacer
	n := 0
	got, err := p.closes(func() (map[string]any, error) {
		if n++; n < 3 {
			return nil, limited
		}
		return ok, nil
	}, time.Now().Add(time.Second))
	if err != nil || n != 3 || len(got) != 1 || got[0].C != 14665 {
		t.Fatalf("n=%d closes=%v err=%v", n, got, err)
	}

	n = 0
	if _, err := p.closes(func() (map[string]any, error) { n++; return nil, errors.New("bad token") }, time.Now().Add(time.Second)); err == nil || n != 1 {
		t.Fatalf("other error retried: n=%d err=%v", n, err)
	}
	if _, err := p.closes(func() (map[string]any, error) { return nil, limited }, time.Now().Add(20*time.Millisecond)); err == nil {
		t.Fatal("no error after the budget")
	}
}

// The user's second chart, 22 Dec: a fall in steps with bounces. Every
// candle is read in turn: no order on the falling ones.
func TestReadTrendCandleByCandle(t *testing.T) {
	closes := []int64{20000, 19350, 18600, 18550, 17700, 16350, 14850, 14400, 17650, 16300, 13300, 10600, 13000, 12650, 13150, 10300, 11150, 12750}
	want := "FFFFFFRFFFRFRFRR" // from the third candle on
	got := ""
	for i := 3; i <= len(closes); i++ {
		switch tr, _ := readTrend(closes[:i]); tr {
		case trendFalling:
			got += "F"
		case trendRising:
			got += "R"
		default:
			got += "-"
		}
	}
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// Active with a silent feed: bought after TGPriceWait, reported unchecked.
func TestActiveWithoutPriceStillBuys(t *testing.T) {
	svc, tg, log, now := pastService(t, true, func() ([]int64, error) { return nil, nil })
	tg.SetOnEvent(func(_, event, detail string) { log.add("", event, detail) })
	if _, err := svc.armTGSignal(context.Background(), tgCall(now), now); err != nil {
		t.Fatal(err)
	}
	svc.applyTGFollowUp(context.Background(), activeMsg(now, 3), now)
	if tg.Position() != nil {
		t.Fatal("bought at once without a price")
	}
	select {
	case sig := <-svc.tfEngine.Signals():
		if sig.Action != strategy.ActionBuy || tg.Position() == nil {
			t.Fatalf("signal %+v", sig)
		}
	case <-time.After(strategy.TGPriceWait + 2*time.Second):
		t.Fatal("a silent feed blocked the caller's Active")
	}
	log.wait(t, strategy.TGNoPriceCheck, 1)
}
