package tgsignal

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// clockDiff records when each channel was asked, on the test's clock.
type clockDiff struct {
	mu    sync.Mutex
	now   time.Time
	asks  map[int64][]time.Time
	flood map[int64]bool // FLOOD_WAIT_7 once for these channels
}

func (c *clockDiff) UpdatesGetChannelDifference(_ context.Context, req *tg.UpdatesGetChannelDifferenceRequest) (tg.UpdatesChannelDifferenceClass, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id := req.Channel.(*tg.InputChannel).ChannelID
	c.asks[id] = append(c.asks[id], c.now)
	if c.flood[id] {
		delete(c.flood, id)
		return nil, tgerr.New(420, "FLOOD_WAIT_7")
	}
	return &tg.UpdatesChannelDifferenceEmpty{Pts: req.Pts, Final: true}, nil
}

// budgetPoller has n channels (ids 1..n); hot reports the hot ones.
func budgetPoller(n int, rps float64, hot map[int64]bool) (*channelPoller, *clockDiff) {
	api := &clockDiff{asks: map[int64][]time.Time{}, flood: map[int64]bool{}}
	p := &channelPoller{api: api, limit: 100, budget: newPollBudget(rps, time.Second, 2*time.Second),
		hot:     func(id int64) bool { return hot[id] },
		deliver: func(tg.MessageClass, bool) {}}
	for i := 1; i <= n; i++ {
		p.chans = append(p.chans, &polledChannel{id: int64(i)})
	}
	return p, api
}

// run ticks the poller from tNow for d at its budget's pace.
func run(t *testing.T, p *channelPoller, api *clockDiff, from time.Time, d time.Duration) time.Time {
	t.Helper()
	now := from
	for now.Before(from.Add(d)) {
		api.mu.Lock()
		api.now = now
		api.mu.Unlock()
		if _, err := p.step(context.Background(), now); err != nil && !tgerr.Is(err, "FLOOD_WAIT") {
			t.Fatal(err)
		}
		p.mu.Lock()
		tick := p.budget.tick()
		p.mu.Unlock()
		now = now.Add(tick)
	}
	return now
}

// maxGap is the longest time between two asks of id after warm (first
// round), and the count.
func maxGap(asks []time.Time) time.Duration {
	var g time.Duration
	for i := 1; i < len(asks); i++ {
		g = max(g, asks[i].Sub(asks[i-1]))
	}
	return g
}

// 2 channels with an open call, 8 without, at 8 requests/s: the call
// channels every 1 s, the others every 2 s, never two asks at once.
func TestPollBudgetHotOneSecondColdTwo(t *testing.T) {
	p, api := budgetPoller(10, 8, map[int64]bool{1: true, 2: true})
	run(t, p, api, tNow, 60*time.Second)
	for id := int64(1); id <= 10; id++ {
		limit := 2*time.Second + 125*time.Millisecond // one tick of slack
		if id <= 2 {
			limit = time.Second + 125*time.Millisecond
		}
		if g := maxGap(api.asks[id][1:]); g > limit {
			t.Errorf("channel %d: longest gap %s, want ≤ %s", id, g, limit)
		}
	}
	perSecond := map[int64]int{}
	seen := map[time.Time]bool{}
	for _, asks := range api.asks {
		for _, a := range asks {
			if seen[a] {
				t.Fatalf("two asks at %s", a)
			}
			seen[a] = true
			perSecond[a.Unix()]++
		}
	}
	for sec, n := range perSecond {
		if n > 8 {
			t.Fatalf("%d asks in second %d, budget 8", n, sec)
		}
	}
}

// A budget too small for everything: call channels keep 1 s, the others
// stretch.
func TestPollBudgetColdStretchesFirst(t *testing.T) {
	p, api := budgetPoller(10, 3, map[int64]bool{1: true})
	run(t, p, api, tNow, 60*time.Second)
	if g := maxGap(api.asks[1][1:]); g > time.Second+400*time.Millisecond {
		t.Fatalf("hot gap %s", g)
	}
	hot, cold := p.budget.intervals(1, 9)
	if hot != time.Second || cold != 4500*time.Millisecond { // 9 cold / (3-1) rps
		t.Fatalf("intervals hot %s cold %s", hot, cold)
	}
	// Full budget: a channel may wait a couple of ticks behind others due.
	if g := maxGap(api.asks[5][1:]); g > cold+700*time.Millisecond {
		t.Fatalf("cold gap %s, want ≤ %s", g, cold)
	}
}

// A FLOOD_WAIT on one channel pauses every channel for its time and
// halves the budget; it climbs back in steps.
func TestPollBudgetFloodWait(t *testing.T) {
	p, api := budgetPoller(4, 8, nil)
	api.flood[3] = true
	run(t, p, api, tNow, 2*time.Second)
	if p.budget.rps != 4 || p.budget.floodUntil.IsZero() {
		t.Fatalf("after flood rps %v until %v", p.budget.rps, p.budget.floodUntil)
	}
	floodAt := p.budget.lastFlood
	// Nothing is asked while paused.
	if c := p.pick(floodAt.Add(6 * time.Second)); c != nil {
		t.Fatalf("channel %d asked during FLOOD_WAIT", c.id)
	}
	// Back after the pause, at half rate; recovers +0.5 per 10 min.
	if c := p.pick(floodAt.Add(8 * time.Second)); c == nil {
		t.Fatal("nothing asked after the pause")
	} else {
		p.done(c, floodAt.Add(8*time.Second), 0)
	}
	p.pick(floodAt.Add(pollRecoverEvery + time.Second))
	if p.budget.rps != 4.5 {
		t.Fatalf("rps after 10 clean min %v, want 4.5", p.budget.rps)
	}
}

// A channel that gets a call is asked every second from then on.
func TestPollBudgetChannelTurnsHot(t *testing.T) {
	hot := map[int64]bool{}
	p, api := budgetPoller(10, 8, hot)
	next := run(t, p, api, tNow, 10*time.Second)
	hot[7] = true
	n := len(api.asks[7])
	run(t, p, api, next, 10*time.Second)
	if got := len(api.asks[7]) - n; got < 9 {
		t.Fatalf("hot channel asked %d times in 10 s", got)
	}
}

// A request still in flight is not sent again.
func TestPollBudgetBusyChannelSkipped(t *testing.T) {
	p, _ := budgetPoller(1, 8, map[int64]bool{1: true})
	c := p.pick(tNow)
	if c == nil {
		t.Fatal("not picked")
	}
	if p.pick(tNow.Add(2*time.Second)) != nil {
		t.Fatal("busy channel picked again")
	}
	p.done(c, tNow.Add(2*time.Second), 0)
	if p.pick(tNow.Add(2*time.Second)) == nil {
		t.Fatal("not picked after done")
	}
}
