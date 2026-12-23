package gateway

import (
	"context"
	"sync"
	"testing"
	"time"
)

type fakeBackup struct {
	mu   sync.Mutex
	got  []byte
	done chan struct{}
}

func (f *fakeBackup) Load(context.Context) ([]byte, error) { return nil, nil }
func (f *fakeBackup) Save(_ context.Context, raw []byte) error {
	f.mu.Lock()
	f.got = raw
	f.mu.Unlock()
	close(f.done)
	return nil
}

func TestSaveTradingBackupWritesTheConfig(t *testing.T) {
	f := &fakeBackup{done: make(chan struct{})}
	saveTradingBackup(f, []byte(`{"killSwitch":true,"realOrdersOff":true}`))
	select {
	case <-f.done:
	case <-time.After(2 * time.Second):
		t.Fatal("config not saved to the backup")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if string(f.got) != `{"killSwitch":true,"realOrdersOff":true}` {
		t.Fatalf("saved %q", f.got)
	}
}

func TestTradingBackupNilIsSafe(t *testing.T) {
	saveTradingBackup(nil, []byte(`{}`))
	if restoreTradingConfig(context.Background(), nil, nil) {
		t.Fatal("restored without a backup")
	}
}
