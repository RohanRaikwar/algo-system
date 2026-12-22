package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"trading-systemv1/internal/llmconf"
	"trading-systemv1/internal/tgsignal"
)

const llmTestKey = "sk-secret-0123456789-WXYZ"

type fakeLLMStore struct {
	mu        sync.Mutex
	raw       []byte
	loadErr   error
	saveErr   error
	saveDelay time.Duration
	saves     int
}

func (f *fakeLLMStore) Load(context.Context) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.raw, f.loadErr
}
func (f *fakeLLMStore) Save(_ context.Context, raw []byte) error {
	time.Sleep(f.saveDelay)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saves++
	if f.saveErr == nil {
		f.raw = raw
	}
	return f.saveErr
}
func (f *fakeLLMStore) Reset() {}

type llmRig struct {
	*tgLLM
	store *fakeLLMStore
	told  chan int64
	mux   *http.ServeMux
}

func newLLMRig(pin string) *llmRig {
	r := &llmRig{store: &fakeLLMStore{}, told: make(chan int64, 10), mux: http.NewServeMux()}
	r.tgLLM = &tgLLM{store: r.store, pin: pin, loadWait: time.Second, saveWait: time.Second,
		announce: func(_ context.Context, v int64) error { r.told <- v; return nil },
		models: func(_ context.Context, c llmconf.Company) ([]string, bool, error) {
			return []string{"a", "b"}, true, nil
		},
		try: func(_ context.Context, c llmconf.Company, text string, onCall bool) (tgsignal.Trial, error) {
			return tgsignal.Trial{MS: 420, Tokens: 1240, Reading: &tgsignal.LLMResult{Kind: "noise", Reason: fmt.Sprint(c.Model, text, onCall)}}, nil
		}}
	registerTGLLMRoutes(r.mux, r.tgLLM)
	return r
}

func (r *llmRig) do(method, path string, body any) (int, string) {
	b, _ := json.Marshal(body)
	w := httptest.NewRecorder()
	r.mux.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(b)))
	return w.Code, w.Body.String()
}

func llmSettings(version int64, c llmconf.Company) llmconf.Config {
	return llmconf.Config{Version: version, On: true, RestMin: 15, Companies: []llmconf.Company{c}}
}

var cerebras = llmconf.Company{Name: "Cerebras", URL: "https://api.cerebras.ai/v1", Model: "qwen", Key: llmTestKey, RPD: 100}

// A save lands in MEGA with its key; the browser, the log and the version
// told to the readers never hold it.
func TestTGLLMSaveHidesKey(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	r := newLLMRig("4321")
	code, out := r.do("POST", "/api/telegram/llm", llmSettings(0, cerebras))
	if code != 200 || !strings.Contains(string(r.store.raw), llmTestKey) {
		t.Fatalf("%d %s", code, out)
	}
	version := <-r.told
	_, got := r.do("GET", "/api/telegram/llm", nil)
	var v tgLLMView
	if err := json.Unmarshal([]byte(got), &v); err != nil || !v.Editable || v.Version != version || len(v.Companies) != 1 ||
		!v.Companies[0].HasKey || v.Companies[0].KeyLast4 != "WXYZ" || v.Companies[0].RPD != 100 {
		t.Fatalf("GET %s", got)
	}
	if all := out + got + logged.String(); strings.Contains(all, "secret") {
		t.Fatalf("key shown: %s", all)
	}
	// Saved again without a key: MEGA still has it.
	c := v.Companies[0].Company
	c.RPD = 500
	if code, out := r.do("POST", "/api/telegram/llm", llmSettings(v.Version, c)); code != 200 || !strings.Contains(string(r.store.raw), llmTestKey) || !strings.Contains(string(r.store.raw), "500") {
		t.Fatalf("%d %s", code, out)
	}
	if next := <-r.told; next <= version {
		t.Fatalf("version %d after %d", next, version)
	}
	// The first window is out of date now.
	if code, _ := r.do("POST", "/api/telegram/llm", llmSettings(v.Version, c)); code != http.StatusConflict {
		t.Fatalf("stale save: %d", code)
	}
	// Another address without the key: refused.
	c.URL = "https://evil.example.com/v1"
	cur, _ := r.current()
	if code, _ := r.do("POST", "/api/telegram/llm", llmSettings(cur.Version, c)); code != http.StatusBadRequest {
		t.Fatalf("key to another address: %d", code)
	}
	if code, _ := r.do("POST", "/api/telegram/llm/test", c); code != http.StatusBadRequest {
		t.Fatalf("test sent the key to another address: %d", code)
	}
}

func TestTGLLMMegaFails(t *testing.T) {
	r := newLLMRig("4321")
	r.store.saveErr = errors.New("quota")
	if code, out := r.do("POST", "/api/telegram/llm", llmSettings(0, cerebras)); code != http.StatusBadGateway || !strings.Contains(out, "not saved") {
		t.Fatalf("%d %s", code, out)
	}
	if c, _ := r.current(); len(c.Companies) != 0 || len(r.told) != 0 {
		t.Fatal("a failed save took effect")
	}
	// Settings that cannot be read are never overwritten.
	r = newLLMRig("4321")
	r.store.loadErr = errors.New("down")
	if code, _ := r.do("POST", "/api/telegram/llm", llmSettings(0, cerebras)); code != http.StatusBadGateway || r.store.saves != 0 {
		t.Fatalf("%d, %d saves", code, r.store.saves)
	}
	r.store.loadErr = nil
	if code, _ := r.do("GET", "/api/telegram/llm", nil); code != 200 {
		t.Fatalf("not read again: %d", code)
	}
}

// A slow save is not reported as done, and still takes effect when it is.
func TestTGLLMSlowSave(t *testing.T) {
	r := newLLMRig("4321")
	r.saveWait, r.store.saveDelay = 20*time.Millisecond, 200*time.Millisecond
	if code, out := r.do("POST", "/api/telegram/llm", llmSettings(0, cerebras)); code != http.StatusGatewayTimeout {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ := r.do("POST", "/api/telegram/llm", llmSettings(0, cerebras)); code != http.StatusConflict {
		t.Fatalf("second save during the first: %d", code)
	}
	<-r.told
	if c, _ := r.current(); len(c.Companies) != 1 {
		t.Fatal("slow save lost")
	}
}

func TestTGLLMNeedsPINAndMega(t *testing.T) {
	r := newLLMRig("")
	r.store.raw, _ = json.Marshal(llmSettings(5, cerebras))
	for _, path := range []string{"/api/telegram/llm", "/api/telegram/llm/test", "/api/telegram/llm/models"} {
		if code, _ := r.do("POST", path, cerebras); code != http.StatusForbidden {
			t.Fatalf("%s without a PIN: %d", path, code)
		}
	}
	if _, out := r.do("GET", "/api/telegram/llm", nil); strings.Contains(out, "WXYZ") || !strings.Contains(out, "TG_ADMIN_PIN") {
		t.Fatalf("open dashboard: %s", out)
	}
	r = newLLMRig("4321")
	r.tgLLM.store = nil
	if code, out := r.do("GET", "/api/telegram/llm", nil); code != 200 || !strings.Contains(out, "MEGA_EMAIL") || strings.Contains(out, `"editable":true`) {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ := r.do("POST", "/api/telegram/llm", llmSettings(0, cerebras)); code != http.StatusForbidden {
		t.Fatalf("saved without MEGA: %d", code)
	}
}

// A test read and the model list work for a company as typed and for a saved
// one without its key; they save nothing and never show the key.
func TestTGLLMTestAndModels(t *testing.T) {
	r := newLLMRig("4321")
	type trial struct {
		llmconf.Company
		Text   string `json:"text"`
		OnCall bool   `json:"on_call"`
	}
	code, out := r.do("POST", "/api/telegram/llm/test", trial{cerebras, "exit now", true})
	if code != 200 || !strings.Contains(out, `"ok":true,"ms":420`) || !strings.Contains(out, `"tokens":1240`) || !strings.Contains(out, "qwenexit nowtrue") || r.store.saves != 0 {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ := r.do("POST", "/api/telegram/llm/test", trial{cerebras, strings.Repeat("x", 2001), false}); code != http.StatusBadRequest {
		t.Fatalf("long message: %d", code)
	}
	if code, out := r.do("POST", "/api/telegram/llm", llmSettings(0, cerebras)); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	cur, _ := r.current()
	saved := cur.Companies[0]
	r.models = func(_ context.Context, c llmconf.Company) ([]string, bool, error) {
		if c.Key != llmTestKey {
			t.Errorf("asked with key %q", c.Key)
		}
		return []string{"a", "b"}, true, nil
	}
	byID, from := llmconf.Company{ID: saved.ID, URL: saved.URL}, llmconf.Company{KeyFrom: saved.ID, URL: saved.URL}
	for _, c := range []llmconf.Company{byID, from} {
		if code, out := r.do("POST", "/api/telegram/llm/models", c); code != 200 || !strings.Contains(out, `{"key_ok":true,"models":["a","b"]}`) {
			t.Fatalf("%d %s", code, out)
		}
		c.URL = "https://evil.example.com/v1"
		c.Name, c.Model = "x", "m"
		for _, path := range []string{"/api/telegram/llm/models", "/api/telegram/llm/test"} {
			if code, _ := r.do("POST", path, c); code != http.StatusBadRequest {
				t.Fatalf("%s sent the key to another address: %d", path, code)
			}
		}
	}
	r.models = func(_ context.Context, c llmconf.Company) ([]string, bool, error) {
		return nil, false, fmt.Errorf("refused %s", c.Key)
	}
	r.try = func(_ context.Context, c llmconf.Company, _ string, _ bool) (tgsignal.Trial, error) {
		return tgsignal.Trial{}, fmt.Errorf("refused %s", c.Key)
	}
	byID.Name, byID.Model = "x", "m"
	for _, path := range []string{"/api/telegram/llm/models", "/api/telegram/llm/test"} {
		if _, out := r.do("POST", path, byID); !strings.Contains(out, "refused") || strings.Contains(out, "secret") {
			t.Fatalf("%s: %s", path, out)
		}
	}
}
