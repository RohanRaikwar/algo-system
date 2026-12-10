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

type fakeLexStore struct {
	shapes map[string]string
	sent   []model.TGLexLearnCmd
}

func (f *fakeLexStore) shapesAll(context.Context) (map[string]string, error) { return f.shapes, nil }
func (f *fakeLexStore) command(_ context.Context, c model.TGLexLearnCmd) error {
	f.sent = append(f.sent, c)
	return nil
}

// GET lists the learned shapes, newest first; POST rejects or resets one
// with the admin PIN.
func TestTGLexLearnHandler(t *testing.T) {
	store := &fakeLexStore{shapes: map[string]string{
		"jhatka kha liya": `{"shape":"jhatka kha liya","kind":"EXIT","agree":5,"state":"learned","updated":"2026-12-09T05:00:00Z"}`,
		"chalo nikal":     `{"shape":"chalo nikal","kind":"EXIT","agree":2,"state":"candidate","updated":"2026-12-10T05:00:00Z"}`,
	}}
	h := makeTGLexLearnHandler(store, "4321")
	do := func(method, auth, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/telegram/lexlearn", strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", "Bearer "+auth)
		}
		w := httptest.NewRecorder()
		h(w, r)
		return w
	}
	var v struct {
		Shapes   []model.TGLexShape `json:"shapes"`
		Editable bool               `json:"editable"`
	}
	w := do(http.MethodGet, "", "")
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || len(v.Shapes) != 2 || v.Shapes[0].Shape != "chalo nikal" || !v.Editable {
		t.Fatalf("GET %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPost, "0000", `{"shape":"jhatka kha liya","action":"reject"}`); w.Code != http.StatusUnauthorized || len(store.sent) != 0 {
		t.Fatalf("wrong PIN: %d", w.Code)
	}
	if w := do(http.MethodPost, "4321", `{"shape":"jhatka kha liya","action":"promote"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad action: %d", w.Code)
	}
	if w := do(http.MethodPost, "4321", `{"shape":"nope","action":"reject"}`); w.Code != http.StatusNotFound {
		t.Fatalf("unknown shape: %d", w.Code)
	}
	if w := do(http.MethodPost, "4321", `{"shape":"jhatka kha liya","action":"reject"}`); w.Code != http.StatusOK || len(store.sent) != 1 {
		t.Fatalf("reject: %d %v", w.Code, store.sent)
	}
}
