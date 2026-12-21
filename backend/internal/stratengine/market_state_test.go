package stratengine

import "testing"

// onMarketState is the small, Redis-free unit under test for the
// pub:market:state handler: on "open" (mdengine publishes this on every WS
// connect, not only the 09:15 open) it must reset the old strike ladder so
// it re-subscribes its full contract list, since a fresh socket forgets
// mdengine's dynamic subscriptions. Any other payload must be a no-op.
func TestOnMarketStateResetsLadderOnOpen(t *testing.T) {
	svc := &Service{}
	svc.ladderSubscribed = map[string]bool{"X": true}
	svc.ladderCenter.Store(2270000)

	svc.onMarketState("closed")
	if svc.ladderCenter.Load() == 0 {
		t.Fatal(`"closed" must not reset the ladder`)
	}
	if len(svc.ladderSubscribed) == 0 {
		t.Fatal(`"closed" must not clear ladderSubscribed`)
	}

	svc.onMarketState("open")
	if svc.ladderCenter.Load() != 0 {
		t.Fatalf("ladderCenter = %d, want reset to 0", svc.ladderCenter.Load())
	}
	if len(svc.ladderSubscribed) != 0 {
		t.Fatalf("ladderSubscribed not cleared: %v", svc.ladderSubscribed)
	}
}
