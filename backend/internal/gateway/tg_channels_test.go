package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"trading-systemv1/internal/model"
)

type fakeTGStore struct {
	keys  map[string]string
	saved []string
}

func (f *fakeTGStore) get(_ context.Context, key string) (string, error) { return f.keys[key], nil }
func (f *fakeTGStore) save(_ context.Context, list string) error {
	f.keys[model.TGChannelsKey] = list
	f.saved = append(f.saved, list)
	return nil
}

func TestTGChannelsHandler(t *testing.T) {
	store := &fakeTGStore{keys: map[string]string{
		model.TGDialogsKey: `[{"chat_id":2304028783,"title":"TRADER HIMANSHU","channel":true}]`,
	}}
	h := makeTGChannelsHandler(store, "4321")
	do := func(method, auth, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/telegram/channels", strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		w := httptest.NewRecorder()
		h(w, r)
		return w
	}

	w := do(http.MethodGet, "", "")
	var v tgChannelsView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || !v.Editable || len(v.Dialogs) != 1 || len(v.Channels) != 0 {
		t.Fatalf("GET %d %s", w.Code, w.Body)
	}

	body := `[{"chat_id":2304028783,"title":"TRADER HIMANSHU","wait_active":true,"need_sl":true,"need_target":true}]`
	// Edit auth is the dashboard session (AuthGate, tested separately), not a
	// per-save PIN header. With a PIN configured, the handler trusts the gate
	// and saves whatever Authorization value arrives.
	if w := do(http.MethodPost, "4321", `[{"chat_id":1,"strategy":"NIFTY50_SR"}]`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad name: %d", w.Code)
	}
	if w := do(http.MethodPost, "", body); w.Code != http.StatusOK || len(store.saved) != 1 ||
		!strings.Contains(store.saved[0], `"strategy":"TG_TRADER_HIMANSHU"`) ||
		!strings.Contains(store.saved[0], `"need_sl":true,"need_target":true`) {
		t.Fatalf("save: %d %v", w.Code, store.saved)
	}

	// No PIN configured: read-only.
	ro := makeTGChannelsHandler(store, "")
	r := httptest.NewRequest(http.MethodPost, "/api/telegram/channels", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer ")
	rw := httptest.NewRecorder()
	ro(rw, r)
	if rw.Code != http.StatusForbidden {
		t.Fatalf("no PIN set: %d", rw.Code)
	}
}
