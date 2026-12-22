package tgsignal

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSeedSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "tg.session")
	body := `{"Version":1,"Data":{}}`
	c := Config{SessionPath: path, SessionB64: base64.StdEncoding.EncodeToString([]byte(body))}

	if ok, err := c.SeedSession(); !ok || err != nil {
		t.Fatalf("seed: %v %v", ok, err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != body {
		t.Fatalf("file %q", got)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	// The volume's file wins on later starts.
	_ = os.WriteFile(path, []byte(`{"newer":true}`), 0o600)
	if ok, _ := c.SeedSession(); ok {
		t.Fatal("overwrote an existing session")
	}
	if ok, err := (Config{SessionPath: filepath.Join(dir, "x"), SessionB64: base64.StdEncoding.EncodeToString([]byte("junk"))}).SeedSession(); ok || err == nil {
		t.Fatal("accepted a non-session value")
	}
}

// The LLM is set up on the dashboard only: old env settings are named once
// in the log and do nothing.
func TestOldLLMEnvUnused(t *testing.T) {
	got := unusedLLMEnv([]string{"TG_LLM=on", "TG_LLM_API_KEY=secret", "TG_LLM_2_BASE_URL=x", "TG_LLM_CTX_MODEL=m", "TG_LLM_REST=15m",
		"TG_LLM_VERIFY_MAX=3s", "TG_LLM_CONCURRENCY=4", "TG_LLM_NOISE_DAY_PCT=80", "TG_LLM_HEDGE_AFTER=1s", "TG_LLM_TARGET_MAX_R=6", "PATH=/bin"})
	want := []string{"TG_LLM", "TG_LLM_2_BASE_URL", "TG_LLM_API_KEY", "TG_LLM_CTX_MODEL", "TG_LLM_REST"}
	if !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}
