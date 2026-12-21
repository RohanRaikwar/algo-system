package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeSessionStore is an in-memory sessionStore for tests.
type fakeSessionStore struct {
	tokens    map[string]bool
	slid      map[string]int // how many times valid() slid each token
	nextTok   string
	createErr error
}

func newFakeStore() *fakeSessionStore {
	return &fakeSessionStore{tokens: map[string]bool{}, slid: map[string]int{}, nextTok: "tok-1"}
}

func (f *fakeSessionStore) create(_ context.Context) (string, error) {
	if f.createErr != nil {
		return "", f.createErr
	}
	f.tokens[f.nextTok] = true
	return f.nextTok, nil
}

func (f *fakeSessionStore) valid(_ context.Context, token string) (bool, error) {
	if token != "" && f.tokens[token] {
		f.slid[token]++
		return true, nil
	}
	return false, nil
}

func (f *fakeSessionStore) revoke(_ context.Context, token string) error {
	delete(f.tokens, token)
	return nil
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("passed"))
	})
}

func TestAuthGate(t *testing.T) {
	store := newFakeStore()
	store.tokens["good"] = true
	gate := AuthGate(okHandler(), store, "123456")

	tests := []struct {
		name   string
		method string
		path   string
		header string
		want   int
	}{
		{"public login", "POST", "/api/auth/login", "", http.StatusOK},
		{"public health", "GET", "/health", "", http.StatusOK},
		{"public healthz", "GET", "/healthz/services", "", http.StatusOK},
		{"public required", "GET", "/api/auth/required", "", http.StatusOK},
		{"preflight", "OPTIONS", "/api/config", "", http.StatusOK},
		{"no token", "GET", "/api/config", "", http.StatusUnauthorized},
		{"bad token", "GET", "/api/config", "Bearer nope", http.StatusUnauthorized},
		{"good token", "GET", "/api/config", "Bearer good", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			gate.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("%s: got %d want %d", tt.name, rec.Code, tt.want)
			}
		})
	}
	if store.slid["good"] == 0 {
		t.Fatal("valid token did not slide TTL")
	}
}

func TestAuthGateWS(t *testing.T) {
	store := newFakeStore()
	store.tokens["good"] = true
	gate := AuthGate(okHandler(), store, "123456")

	// Missing sid -> 401.
	rec := httptest.NewRecorder()
	gate.ServeHTTP(rec, httptest.NewRequest("GET", "/ws", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/ws no sid: got %d want 401", rec.Code)
	}
	// Good sid in query -> pass.
	rec = httptest.NewRecorder()
	gate.ServeHTTP(rec, httptest.NewRequest("GET", "/ws?sid=good&last_ts=5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/ws good sid: got %d want 200", rec.Code)
	}
}

func TestAuthGateWebAuthnPaths(t *testing.T) {
	store := newFakeStore()
	gate := AuthGate(okHandler(), store, "123456")

	cases := []struct {
		path string
		want int
	}{
		// Unlock endpoints are public (no session yet).
		{"/api/auth/webauthn/available", http.StatusOK},
		{"/api/auth/webauthn/login/begin", http.StatusOK},
		{"/api/auth/webauthn/login/finish", http.StatusOK},
		// Registration needs a session.
		{"/api/auth/webauthn/register/begin", http.StatusUnauthorized},
		{"/api/auth/webauthn/devices", http.StatusUnauthorized},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		gate.ServeHTTP(rec, httptest.NewRequest("POST", c.path, nil))
		if rec.Code != c.want {
			t.Fatalf("%s: got %d want %d", c.path, rec.Code, c.want)
		}
	}
}

func TestAuthGateDisabled(t *testing.T) {
	store := newFakeStore()
	gate := AuthGate(okHandler(), store, "") // no PIN -> auth off
	rec := httptest.NewRecorder()
	gate.ServeHTTP(rec, httptest.NewRequest("GET", "/api/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("auth disabled: got %d want 200", rec.Code)
	}
}

func TestAuthLoginHandler(t *testing.T) {
	store := newFakeStore()
	mux := http.NewServeMux()
	RegisterAuthRoutes(mux, store, "123456")

	// Wrong password -> 401.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"password":"000000"}`))
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: got %d want 401", rec.Code)
	}

	// Right password -> token.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"password":"123456"}`))
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("right password: got %d want 200", rec.Code)
	}
	var out struct {
		Token string `json:"token"`
		TTL   int    `json:"ttl"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Token == "" || out.TTL != authSessionTTLSecs {
		t.Fatalf("bad login response: %+v", out)
	}

	// Logout revokes.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/api/auth/logout", nil)
	req.Header.Set("Authorization", "Bearer "+out.Token)
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("logout: got %d want 204", rec.Code)
	}
	if ok, _ := store.valid(context.Background(), out.Token); ok {
		t.Fatal("token still valid after logout")
	}
}

func TestAuthRequired(t *testing.T) {
	for _, tc := range []struct {
		pin  string
		want bool
	}{{"123456", true}, {"", false}} {
		store := newFakeStore()
		mux := http.NewServeMux()
		RegisterAuthRoutes(mux, store, tc.pin)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/auth/required", nil))
		var out struct {
			Required bool `json:"required"`
		}
		_ = json.NewDecoder(rec.Body).Decode(&out)
		if out.Required != tc.want {
			t.Fatalf("pin=%q required=%v want %v", tc.pin, out.Required, tc.want)
		}
	}
}

func TestAuthLoginDisabled(t *testing.T) {
	store := newFakeStore()
	mux := http.NewServeMux()
	RegisterAuthRoutes(mux, store, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/auth/login", bytes.NewReader([]byte(`{"password":"x"}`)))
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("login with no pin: got %d want 403", rec.Code)
	}
}
