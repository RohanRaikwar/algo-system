package stratengine

import (
	"context"
	"sync"
	"testing"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// streamRedis connects to a local Redis (DB 15) or skips the test.
func streamRedis(t *testing.T) *goredis.Client {
	t.Helper()
	c := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:6379", DB: 15})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := c.Ping(ctx).Err(); err != nil {
		c.Close()
		t.Skipf("no local redis: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

type gotPayloads struct {
	mu sync.Mutex
	p  []string
}

func (g *gotPayloads) add(p string) { g.mu.Lock(); g.p = append(g.p, p); g.mu.Unlock() }
func (g *gotPayloads) list() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.p...)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Entries written while the reader is down are read when it starts again,
// from the last id it applied; a first start reads only new entries.
func TestTGStreamResumesAfterRestart(t *testing.T) {
	c := streamRedis(t)
	ctx := context.Background()
	stream, lastKey := "test:"+model.TGSignalStream, "test:"+model.TGSignalStreamLastKey
	c.Del(ctx, stream, lastKey)
	t.Cleanup(func() { c.Del(context.Background(), stream, lastKey) })
	add := func(p string) {
		if err := c.XAdd(ctx, &goredis.XAddArgs{Stream: stream, Values: map[string]any{"p": p}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	add("before-first-start") // no saved id: not read

	got := &gotPayloads{}
	run := func() context.CancelFunc {
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { readTGStream(rctx, c, stream, lastKey, got.add); close(done) }()
		return func() { cancel(); <-done }
	}
	stop := run()
	time.Sleep(300 * time.Millisecond) // reader has found its start id
	add("a")
	waitFor(t, func() bool { return len(got.list()) == 1 })
	stop()

	add("b") // while stopped
	add("c")
	stop = run()
	defer stop()
	waitFor(t, func() bool { return len(got.list()) == 3 })
	if l := got.list(); l[0] != "a" || l[1] != "b" || l[2] != "c" {
		t.Fatalf("payloads %v", l)
	}
	last, _ := c.Get(ctx, lastKey).Result()
	ids, _ := c.XRevRangeN(ctx, stream, "+", "-", 1).Result()
	if len(ids) != 1 || last != ids[0].ID {
		t.Fatalf("saved %q, newest %v", last, ids)
	}
}

func TestTGFollowUpExitNeverTooOldSameDay(t *testing.T) {
	now := time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC) // 11:30 IST
	old := now.Add(-10 * time.Minute)
	if !model.TGExit.Closes() || !model.TGSLHit.Closes() || !model.TGCancel.Closes() || model.TGMoveSL.Closes() || model.TGActivate.Closes() {
		t.Fatal("Closes")
	}
	if !sameISTDay(old, now) || sameISTDay(now.Add(-24*time.Hour), now) {
		t.Fatal("sameISTDay")
	}
}
