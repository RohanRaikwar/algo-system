package orderexec

import (
	"testing"
	"time"
)

func TestLogStagesKeepsRecentAcks(t *testing.T) {
	oe := &OrderExecutor{}
	for i := 0; i < ackKeep+5; i++ {
		oe.logStages("BUY", "S", "SYM", stageTimes{placeAck: time.Duration(i+1) * time.Millisecond})
	}
	oe.logStages("SELL", "S", "SYM", stageTimes{placeAck: 900 * time.Millisecond, failed: true})
	snap := oe.PlaceAckSnapshot()
	if len(snap.Recent) != ackKeep {
		t.Fatalf("kept %d, want %d", len(snap.Recent), ackKeep)
	}
	if r := snap.Recent[0]; r.OK || r.MS != 900 || r.Direction != "SELL" {
		t.Fatalf("newest %+v", r)
	}
	if snap.Count != ackKeep-1 || snap.LastMS != float64(ackKeep+5) {
		t.Fatalf("snapshot %+v", snap)
	}
}
