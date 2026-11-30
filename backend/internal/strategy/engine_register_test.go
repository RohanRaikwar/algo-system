package strategy

import (
	"context"
	"testing"
	"time"

	"trading-systemv1/internal/model"
)

// Register while RunTicks iterates must not race (a Telegram channel
// added from the dashboard); the new strategy sees later ticks.
func TestTFEngineRegisterWhileRunning(t *testing.T) {
	e := NewTFEngine(64)
	ticks := make(chan model.Tick)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go e.RunTicks(ctx, ticks)

	s := NewTelegramSignal("TG_X", 65, TelegramSignalConfig{ArmFor: time.Hour})
	done := make(chan struct{})
	go func() {
		for i := 0; i < 200; i++ {
			ticks <- model.Tick{Exchange: "NFO", Token: "1", Price: 100}
		}
		close(done)
	}()
	e.Register(s)
	<-done
	if got := e.list(); len(got) != 1 || got[0] != TFStrategy(s) {
		t.Fatalf("registered %v", got)
	}
}
