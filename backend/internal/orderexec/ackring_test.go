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

func TestLogStagesCarriesTriggerTiming(t *testing.T) {
	oe := &OrderExecutor{}
	trig := time.Now().Add(-150 * time.Millisecond)
	oe.logStages("BUY", "S", "SYM", stageTimes{placeAck: 40 * time.Millisecond, journal: 2 * time.Millisecond,
		persist: 3 * time.Millisecond, triggerAt: trig, triggerLagMS: 700, recvToExec: 100 * time.Millisecond})
	oe.logStages("BUY", "S", "SYM", stageTimes{placeAck: 50 * time.Millisecond})
	snap := oe.PlaceAckSnapshot()
	with, without := snap.Recent[1], snap.Recent[0]
	if with.TGLagMS != 700 || with.RecvToExecMS != 100 || with.JournalMS != 2 || with.PersistMS != 3 || with.TotalMS < 150 {
		t.Fatalf("with trigger: %+v", with)
	}
	if without.TotalMS != 0 || without.TGLagMS != 0 {
		t.Fatalf("without trigger must have no total: %+v", without)
	}
	if snap.AvgTotalMS < 150 {
		t.Fatalf("avg total %v", snap.AvgTotalMS)
	}
}
