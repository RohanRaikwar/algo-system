package tgsignal

import (
	"os"
	"path/filepath"
	"testing"
)

// New must build the whole service: nothing else runs its wiring in tests.
func TestNewBuilds(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "tg.session")
	if err := os.WriteFile(session, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc, err := New(Config{SessionPath: session, JournalPath: filepath.Join(dir, "j.db"), RedisAddr: "127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.journal.Close()
	if svc.h == nil || svc.h.ctxs.onDiff == nil || svc.h.remote == nil || svc.companies == nil || svc.h.llmOn() {
		t.Fatalf("handler %+v", svc.h)
	}
}
