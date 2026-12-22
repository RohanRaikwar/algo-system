package tgsignal

import (
	"slices"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Many channels with an open call must not starve the others: a new call
// there is worthless after TG_MAX_AGE (60 s).
func TestPollBudgetColdKeepsAShare(t *testing.T) {
	hot := map[int64]bool{}
	for id := int64(1); id <= 8; id++ {
		hot[id] = true
	}
	p, api := budgetPoller(20, 8, hot)
	run(t, p, api, tNow, 60*time.Second)
	for id := int64(1); id <= 20; id++ {
		limit := 10 * time.Second
		if hot[id] {
			limit = 2 * time.Second
		}
		if n := len(api.asks[id]); n < 3 {
			t.Errorf("channel %d: asked %d times in a minute", id, n)
			continue
		}
		if g := maxGap(api.asks[id][1:]); g > limit {
			t.Errorf("channel %d (hot %v): longest gap %s, want ≤ %s", id, hot[id], g, limit)
		}
	}
}

// Few cold channels take only what they need: the call channels keep 1 s.
func TestPollBudgetReserveOnlyWhenNeeded(t *testing.T) {
	b := newPollBudget(8, time.Second, 2*time.Second)
	if hot, cold := b.intervals(7, 2); hot != time.Second || cold != 2*time.Second {
		t.Fatalf("hot %s cold %s, want 1s and 2s", hot, cold)
	}
}

// A call past its arm window whose DROPPED never came keeps no channel hot.
func TestHasOpenIgnoresLapsedCall(t *testing.T) {
	cs := newContexts()
	tc, _ := cs.open(model.TGSignal{ChatID: 5, MsgID: 1}, true, time.Now())
	tc.armUntil = time.Now().Add(-time.Minute)
	if cs.hasOpen(5) {
		t.Fatal("a lapsed call counts as open")
	}
	tc.held = true
	if !cs.hasOpen(5) {
		t.Fatal("a held call must count as open")
	}
}

// The operator is told once per spell, in market hours only.
func TestPollSlowTellsOnce(t *testing.T) {
	var s pollSlow
	var got []bool
	for _, c := range []struct {
		cold   time.Duration
		market bool
	}{{40 * time.Second, true}, {50 * time.Second, true}, {2 * time.Second, true}, {40 * time.Second, true}, {40 * time.Second, false}} {
		got = append(got, s.check(c.cold, time.Minute, c.market) != "")
	}
	if want := []bool{true, false, false, true, false}; !slices.Equal(got, want) {
		t.Fatalf("told %v, want %v", got, want)
	}
}
