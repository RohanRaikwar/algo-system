package tgsignal

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"
)

// What was posted while tgsignal was down is fetched at the next start: the
// poller goes on from the position it saved.
func TestPollerResumesFromSavedPosition(t *testing.T) {
	ctx := context.Background()
	h, _, _ := newTestHandler(t, nil)
	svc := &Service{h: h, rdb: ownRedis(t)}
	p, _ := newTestPoller(&fakeDiff{res: []tg.UpdatesChannelDifferenceClass{
		&tg.UpdatesChannelDifference{Pts: 150, Final: true}}})
	if _, err := p.step(ctx, tNow); err != nil {
		t.Fatal(err)
	}
	pos := newPollPositions(svc)
	pos.save(ctx, p, tNow)

	// The next start: Telegram's dialog says 180.
	start := func(at time.Time, pts int) int {
		chans := []*polledChannel{{id: 42, pts: pts}}
		newPollPositions(svc).resume(ctx, chans, at)
		return chans[0].pts
	}
	if got := start(tNow.Add(time.Hour), 180); got != 150 {
		t.Fatalf("starts at %d, want the saved 150", got)
	}
	if got := start(tNow.Add(time.Hour), 120); got != 120 {
		t.Fatalf("a saved position ahead of the channel was used: %d", got)
	}
	if got := start(tNow.Add(4*24*time.Hour), 180); got != 180 {
		t.Fatalf("a position days old was used: %d", got)
	}
}

// The position moves only once every message before it is handled: a crash
// in between fetches them again.
func TestPollPositionWaitsForMessages(t *testing.T) {
	ctx := context.Background()
	h, _, _ := newTestHandler(t, nil)
	svc := &Service{h: h, rdb: ownRedis(t)}
	p, _ := newTestPoller(&fakeDiff{res: []tg.UpdatesChannelDifferenceClass{
		&tg.UpdatesChannelDifference{Pts: 150, Final: true}}})
	_, _ = p.step(ctx, tNow)
	saved := func() bool {
		chans := []*polledChannel{{id: 42, pts: 180}}
		newPollPositions(svc).resume(ctx, chans, tNow)
		return chans[0].pts == 150
	}
	pos := newPollPositions(svc)
	h.r.add(1) // an LLM read still running
	pos.save(ctx, p, tNow)
	if saved() {
		t.Fatal("saved past an unhandled message")
	}
	h.r.add(-1)
	pos.save(ctx, p, tNow)
	if !saved() {
		t.Fatal("not saved")
	}
}

// Telegram cannot replay a gap that is too long: the operator is told when
// a call is open.
func TestPollGapTooLongAlerts(t *testing.T) {
	h, _, _, _, alerts := ambiguousSetup(t, nil)
	d := &tg.Dialog{}
	d.SetPts(500)
	p, _ := newTestPoller(&fakeDiff{res: []tg.UpdatesChannelDifferenceClass{&tg.UpdatesChannelDifferenceTooLong{Dialog: d}}})
	p.gap = h.pollGap
	if _, err := p.step(context.Background(), tNow); err != nil {
		t.Fatal(err)
	}
	if len(*alerts) != 1 || !strings.Contains((*alerts)[0], "42") {
		t.Fatalf("alerts %v", *alerts)
	}
	h.pollGap(43) // no open call there
	if len(*alerts) != 1 {
		t.Fatalf("alerts %v", *alerts)
	}
}
