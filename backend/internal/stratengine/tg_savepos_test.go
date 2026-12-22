package stratengine

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// firstSetHook holds the first SET until release closes (or 500ms).
type firstSetHook struct {
	n       atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (h *firstSetHook) BeforeProcess(ctx context.Context, cmd goredis.Cmder) (context.Context, error) {
	if strings.EqualFold(cmd.Name(), "set") && h.n.Add(1) == 1 {
		close(h.started)
		select {
		case <-h.release:
		case <-time.After(500 * time.Millisecond):
		}
	}
	return ctx, nil
}
func (h *firstSetHook) AfterProcess(context.Context, goredis.Cmder) error { return nil }
func (h *firstSetHook) BeforeProcessPipeline(ctx context.Context, _ []goredis.Cmder) (context.Context, error) {
	return ctx, nil
}
func (h *firstSetHook) AfterProcessPipeline(context.Context, []goredis.Cmder) error { return nil }

// Two saves of one strategy overlap: the newer stop is what Redis keeps,
// though the older save is slow.
func TestSaveTGPositionKeepsNewestStop(t *testing.T) {
	now := time.Date(2026, 10, 27, 10, 0, 0, 0, markethours.IST)
	svc, _ := tgService(&offlineFake{known: map[int64]bool{24500: true}})
	parkRedis(t, svc)
	ctx := context.Background()
	if _, err := svc.armTGSignal(ctx, tgCall(now), now); err != nil {
		t.Fatal(err)
	}
	name := strategy.TelegramSignalName
	tg := svc.tgByName(name)
	if sig := tg.OnTick(model.Tick{Exchange: "NFO", Token: "CE24500", Price: 12050, EventTS: now.Add(time.Minute)}); sig == nil {
		t.Fatal("no entry")
	}
	hook := &firstSetHook{started: make(chan struct{}), release: make(chan struct{})}
	svc.flushTGOutcomes(2 * time.Second) // the client must be idle to take a hook
	svc.redisWriter.Client().AddHook(hook)

	old := make(chan struct{})
	go func() { svc.saveTGPosition(ctx, name); close(old) }()
	<-hook.started
	if err := tg.SetLevels(tgCall(now).Side(), "CE24500", strategy.LevelEdit{FNOSL: 11000}); err != nil {
		t.Fatal(err)
	}
	svc.saveTGPosition(ctx, name)
	close(hook.release)
	<-old

	raw, err := svc.redisWriter.Client().Get(ctx, model.TGPositionKeyFor(name)).Result()
	if err != nil {
		t.Fatal(err)
	}
	var p strategy.TGPosition
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	if p.SL != 11000 {
		t.Fatalf("saved stop %d, want the newest 11000", p.SL)
	}
}
