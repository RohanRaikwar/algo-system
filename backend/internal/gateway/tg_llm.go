package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/llmconf"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/tgsignal"
)

// tgLLM serves the LLM companies of the dashboard (Telegram → LLM reader →
// Manage). The settings hold keys: they are kept in MEGA, and here in memory.
// Redis gets only the version number, the browser the settings without keys.
type tgLLM struct {
	store    llmconf.Store // nil = no MEGA login: nothing can be saved
	announce func(ctx context.Context, version int64) error
	// models and try ask the company itself: its model list and whether that
	// proves the key, and one test read that trades nothing.
	models func(ctx context.Context, c llmconf.Company) (list []string, keyOK bool, err error)
	try    func(ctx context.Context, c llmconf.Company, text string, onCall bool) (tgsignal.Trial, error)
	pin    string
	// How long a request waits for MEGA. The work goes on after it.
	loadWait, saveWait time.Duration

	load sync.Mutex // one read of the file at a time
	save sync.Mutex // one save at a time

	mu     sync.Mutex
	cfg    llmconf.Config
	loaded bool
}

func newTGLLM(rdb *goredis.Client) *tgLLM {
	env := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	return &tgLLM{
		store: llmconf.NewStore(env("MEGA_EMAIL"), env("MEGA_PASSWORD"), env("MEGA_ROOT_DIR")),
		announce: func(ctx context.Context, version int64) error {
			return rdb.Set(ctx, model.TGLLMVersionKey, version, 0).Err()
		},
		models: func(ctx context.Context, c llmconf.Company) ([]string, bool, error) {
			client := llmconf.Client(15 * time.Second)
			defer client.CloseIdleConnections()
			return llmconf.CheckKey(ctx, client, c.URL, c.Key)
		},
		try: tgsignal.TryRead, pin: env("TG_ADMIN_PIN"), loadWait: 40 * time.Second, saveWait: 60 * time.Second,
	}
}

func registerTGLLMRoutes(mux *http.ServeMux, t *tgLLM) {
	mux.HandleFunc("/api/telegram/llm", t.handle)
	mux.HandleFunc("/api/telegram/llm/test", t.handleTest)
	mux.HandleFunc("/api/telegram/llm/models", t.handleModels)
}

// tgLLMView is what the browser gets.
type tgLLMView struct {
	llmconf.View
	Editable bool `json:"editable"`
	// Problem: why nothing can be saved.
	Problem string `json:"problem,omitempty"`
}

const (
	llmNoPIN  = "editing is off: set TG_ADMIN_PIN on the gateway"
	llmNoMega = "the keys are kept in MEGA: set MEGA_EMAIL and MEGA_PASSWORD on the server"
)

var (
	errLLMSlow   = errors.New("MEGA is slow to answer")
	errLLMNoMega = errors.New(llmNoMega)
)

func (t *tgLLM) current() (llmconf.Config, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cfg, t.loaded
}

func (t *tgLLM) set(c llmconf.Config) {
	t.mu.Lock()
	t.cfg, t.loaded = c, true
	t.mu.Unlock()
}

// settings returns the settings, read from MEGA the first time.
func (t *tgLLM) settings() (llmconf.Config, error) {
	if c, ok := t.current(); ok {
		return c, nil
	}
	if t.store == nil {
		return llmconf.Config{}, errLLMNoMega
	}
	done := make(chan error, 1)
	go func() {
		t.load.Lock()
		defer t.load.Unlock()
		if _, ok := t.current(); ok {
			done <- nil
			return
		}
		raw, err := t.store.Load(context.Background())
		var c llmconf.Config
		if err == nil {
			c, err = llmconf.Parse(raw)
		}
		if err == nil {
			t.set(c)
			if c.Version > 0 {
				go t.tell(c.Version) // Redis may be new, or missed it
			}
		}
		done <- err
	}()
	select {
	case err := <-done:
		c, _ := t.current()
		return c, err
	case <-time.After(t.loadWait):
		return llmconf.Config{}, errLLMSlow
	}
}

// tell gives tgsignal and llmreader the new version, until Redis takes it or
// a newer one is saved.
func (t *tgLLM) tell(version int64) {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := t.announce(ctx, version)
		cancel()
		if err == nil {
			return
		}
		log.Printf("[gateway] LLM settings: version not announced, trying again: %v", err)
		time.Sleep(5 * time.Second)
		if c, _ := t.current(); c.Version > version {
			return
		}
	}
}

func (t *tgLLM) view(c llmconf.Config) tgLLMView {
	v := tgLLMView{View: c.View(), Editable: t.pin != "" && t.store != nil}
	switch {
	case t.store == nil:
		v.Problem = llmNoMega
	case t.pin == "":
		v.Problem = llmNoPIN
		for i := range v.Companies { // an open dashboard shows nothing of a key
			v.Companies[i].KeyLast4 = ""
		}
	}
	return v
}

func (t *tgLLM) handle(w http.ResponseWriter, r *http.Request) {
	SetCORS(w, r)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodOptions:
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		c, err := t.settings()
		if err != nil && !errors.Is(err, errLLMNoMega) {
			http.Error(w, "could not read the settings from MEGA: "+err.Error(), http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(t.view(c))
	case http.MethodPost:
		var in llmconf.Config
		if !t.edit(w, r, &in) {
			return
		}
		c, status, err := t.put(in)
		if err != nil {
			http.Error(w, err.Error(), status)
			return
		}
		_ = json.NewEncoder(w).Encode(t.view(c))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// edit checks that the request may change the settings and reads it into v.
// The login itself is AuthGate's (see makeTGChannelsHandler).
func (t *tgLLM) edit(w http.ResponseWriter, r *http.Request, v any) bool {
	switch {
	case t.pin == "":
		http.Error(w, llmNoPIN, http.StatusForbidden)
	case t.store == nil:
		http.Error(w, llmNoMega, http.StatusForbidden)
	case json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(v) != nil:
		http.Error(w, "invalid JSON", http.StatusBadRequest)
	default:
		return true
	}
	return false
}

// put saves in. It answers once MEGA has the file; the new settings count
// only then.
func (t *tgLLM) put(in llmconf.Config) (llmconf.Config, int, error) {
	old, err := t.settings()
	if err != nil { // without the saved keys a save would lose them
		return old, http.StatusBadGateway, errors.New("not saved, could not read the settings from MEGA: " + err.Error())
	}
	if !t.save.TryLock() {
		return old, http.StatusConflict, errors.New("another save is still running, try again in a moment")
	}
	unlock := t.save.Unlock
	old, _ = t.current()
	if in.Version != old.Version {
		unlock()
		return old, http.StatusConflict, errors.New("the settings were changed in another window: close this one and open it again")
	}
	next, err := llmconf.Merge(old, in)
	if err != nil {
		unlock()
		return old, http.StatusBadRequest, err
	}
	next.Version = max(time.Now().UnixMilli(), old.Version+1)
	raw, err := json.Marshal(next)
	if err != nil {
		unlock()
		return old, http.StatusInternalServerError, errors.New("not saved")
	}
	done := make(chan error, 1)
	go func() {
		defer unlock()
		err := t.store.Save(context.Background(), raw)
		if err == nil {
			t.set(next)
			log.Printf("[gateway] LLM settings saved: version %d, %d companies, on=%v", next.Version, len(next.Companies), next.On)
			go t.tell(next.Version)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			return old, http.StatusBadGateway, errors.New("not saved, MEGA refused it: " + err.Error())
		}
		return next, http.StatusOK, nil
	case <-time.After(t.saveWait):
		return old, http.StatusGatewayTimeout, errors.New("MEGA is slow: the save is still running. Open this window again in a minute to see if it went through")
	}
}

// trialTextMax is the longest test message, in characters.
const trialTextMax = 2000

// handleTest is POST /api/telegram/llm/test: one message read by a company
// as typed, saved or not. Nothing is traded, published or stored.
func (t *tgLLM) handleTest(w http.ResponseWriter, r *http.Request) {
	var in struct {
		llmconf.Company
		Text string `json:"text"` // empty = a sample call
		// OnCall: read as a message about an open call (a sample one).
		OnCall bool `json:"on_call"`
	}
	old, ok := t.ask(w, r, &in)
	if !ok {
		return
	}
	if utf8.RuneCountInString(in.Text) > trialTextMax {
		http.Error(w, "the message is too long", http.StatusBadRequest)
		return
	}
	c, err := llmconf.MergeCompany(old, in.Company)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	trial, err := t.try(ctx, c, in.Text, in.OnCall)
	res := struct {
		OK bool `json:"ok"`
		tgsignal.Trial
		Error string `json:"error,omitempty"`
	}{OK: err == nil, Trial: trial}
	if err != nil {
		res.Error = llmconf.Redact(err.Error(), c.Key)
	}
	_ = json.NewEncoder(w).Encode(res)
}

// handleModels is POST /api/telegram/llm/models: the models the company
// offers for the key typed or saved. key_ok false = the list does not prove
// the key.
func (t *tgLLM) handleModels(w http.ResponseWriter, r *http.Request) {
	var in llmconf.Company
	old, ok := t.ask(w, r, &in)
	if !ok {
		return
	}
	c, err := llmconf.WithKey(old, in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	models, keyOK, err := t.models(ctx, c)
	if err != nil {
		http.Error(w, llmconf.Redact(err.Error(), c.Key), http.StatusBadGateway)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"models": models, "key_ok": keyOK})
}

// ask reads a POST that asks a company something into v and returns the
// saved settings; false = answered already.
func (t *tgLLM) ask(w http.ResponseWriter, r *http.Request, v any) (llmconf.Config, bool) {
	SetCORS(w, r)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodOptions:
		w.WriteHeader(http.StatusOK)
		return llmconf.Config{}, false
	case http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return llmconf.Config{}, false
	}
	if !t.edit(w, r, v) {
		return llmconf.Config{}, false
	}
	old, err := t.settings()
	if err != nil {
		http.Error(w, "could not read the settings from MEGA: "+err.Error(), http.StatusBadGateway)
		return old, false
	}
	return old, true
}
