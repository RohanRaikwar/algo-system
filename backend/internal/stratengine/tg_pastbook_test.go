package stratengine

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"trading-systemv1/internal/markethours"
)

const ceKey = "NFO:CE24500"

func loadBook(t *testing.T, b *pastBook, now time.Time, closes ...pastClose) {
	t.Helper()
	<-b.load(ceKey, now, func() ([]pastClose, error) { return closes, nil })
	if _, err := b.result(ceKey, now); err != nil {
		t.Fatal(err)
	}
}

// Live prices continue the downloaded candles over a minute change, only
// for followed contracts, and at most pastKept closes are kept.
func TestPastBookLivePrices(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 56, 20, 0, markethours.IST)
	var b pastBook
	b.tick(ceKey, 100, now)
	b.tick("NFO:OTHER", 100, now)
	if len(b.m) != 0 {
		t.Fatalf("stored contracts nobody called: %v", b.m)
	}
	loadBook(t, &b, now, bars(now, 100, 110, 120)...)
	b.tick(ceKey, 125, now.Add(5*time.Second))
	b.tick(ceKey, 130, now.Add(time.Minute))
	b.tick(ceKey, 131, now.Add(time.Minute+time.Second))
	b.tick(ceKey, 1, now) // late tick of a closed minute
	b.tick("NFO:OTHER", 100, now)
	got, ok := b.ready(ceKey, now.Add(time.Minute+2*time.Second))
	// 131 is the running minute's price: not a finished candle.
	if !ok || !slices.Equal(got, []int64{100, 110, 125}) || len(b.m) != 1 {
		t.Fatalf("closes %v ok=%v contracts=%d", got, ok, len(b.m))
	}
	for i := 2; i < 100; i++ {
		b.tick(ceKey, 200, now.Add(time.Duration(i)*time.Minute))
	}
	if n := len(b.m[ceKey].closes); n != int(pastKept) {
		t.Fatalf("%d closes kept, want %d", n, pastKept)
	}
	b.drop(ceKey)
	if len(b.m) != 0 {
		t.Fatal("ended contract still kept")
	}
}

// Old, too few or broken candles are downloaded again.
func TestPastBookNotReady(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 56, 20, 0, markethours.IST)
	var b pastBook
	if _, ok := b.ready(ceKey, now); ok {
		t.Fatal("ready without candles")
	}
	loadBook(t, &b, now, bars(now, 100, 110, 120)...) // the last one still runs
	if _, ok := b.ready(ceKey, now); ok {
		t.Fatal("ready with 2 finished candles")
	}
	loadBook(t, &b, now, bars(now, 90, 100, 110, 120)...)
	if _, ok := b.ready(ceKey, now); !ok {
		t.Fatal("not ready with 3 candles")
	}
	if _, ok := b.ready(ceKey, now.Add(3*time.Minute)); ok {
		t.Fatal("ready with old candles")
	}
	b.tick(ceKey, 120, now.Add(5*time.Minute)) // the feed was down
	if _, ok := b.ready(ceKey, now.Add(5*time.Minute)); ok {
		t.Fatal("ready with a hole")
	}
}

// Two readers share one download.
func TestPastBookOneDownload(t *testing.T) {
	now := time.Now()
	var b pastBook
	var n atomic.Int32
	gate := make(chan struct{})
	get := func() ([]pastClose, error) { n.Add(1); <-gate; return bars(now, 1, 2, 3), nil }
	x, y := b.load(ceKey, now, get), b.load(ceKey, now, get)
	close(gate)
	<-x
	<-y
	if n.Load() != 1 {
		t.Fatalf("%d downloads", n.Load())
	}
	<-b.load(ceKey, now, func() ([]pastClose, error) { return nil, errors.New("down") })
	if _, err := b.result(ceKey, now); err == nil {
		t.Fatal("failed download not reported")
	}
}

// Preparing a call streams its contract and loads its candles, buys and
// arms nothing, and is undone when no call follows.
func TestPrepareTGCall(t *testing.T) {
	defer func(d time.Duration) { tgPrepareKeep = d }(tgPrepareKeep)
	tgPrepareKeep = 100 * time.Millisecond
	open := time.Date(2026, 12, 22, 10, 56, 0, 0, markethours.IST)
	kept := func(svc *Service) bool {
		svc.pastBook.mu.RLock()
		defer svc.pastBook.mu.RUnlock()
		return svc.pastBook.m[ceKey] != nil
	}
	for _, follows := range []bool{false, true} {
		svc, tg, _, _ := pastService(t, false, func() ([]int64, error) { return risingCloses, nil })
		var subs atomic.Int32
		svc.subscribeHook = func([]string) { subs.Add(1) }
		if err := svc.prepareTGCall(context.Background(), tgCall(open), open); err != nil {
			t.Fatal(err)
		}
		if subs.Load() != 1 || !kept(svc) {
			t.Fatalf("subscribed %d, candles followed %v", subs.Load(), kept(svc))
		}
		if len(tg.Arms()) != 0 || tg.Position() != nil {
			t.Fatal("preparing armed or bought")
		}
		if follows {
			if _, err := svc.armTGSignal(context.Background(), tgCall(open), open); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(200 * time.Millisecond)
		if kept(svc) != follows {
			t.Fatalf("call follows=%v but candles kept=%v", follows, kept(svc))
		}
	}
}

func TestPrepareTGCallRefused(t *testing.T) {
	svc, _, _, _ := pastService(t, false, func() ([]int64, error) { t.Error("candles read"); return nil, nil })
	svc.subscribeHook = func([]string) { t.Error("subscribed") }
	open := time.Date(2026, 12, 22, 10, 56, 0, 0, markethours.IST)
	next := tgCall(open)
	next.ForNextDay = true
	if svc.prepareTGCall(context.Background(), next, open) == nil {
		t.Error("next-day call prepared")
	}
	closed := open.Add(8 * time.Hour)
	if svc.prepareTGCall(context.Background(), tgCall(closed), closed) == nil {
		t.Error("prepared with the market closed")
	}
}
