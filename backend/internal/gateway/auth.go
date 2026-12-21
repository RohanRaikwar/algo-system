package gateway

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	goredis "github.com/go-redis/redis/v8"
)

// Dashboard session auth. A correct password (TG_ADMIN_PIN) mints an opaque
// session token stored in Redis with a sliding TTL; every authenticated request
// renews it. AuthGate wraps the whole mux so all /api and /ws traffic needs a
// valid token. With no PIN set, auth is disabled and everything passes through.

const (
	// authSessionPrefix namespaces session tokens in Redis. A plain key, not a
	// pub:/cmd:/config: channel, so model.TestChannelNamesOnlyInChannelsGo does
	// not apply.
	authSessionPrefix = "auth:session:"
	// authSessionTTL is the sliding session lifetime.
	authSessionTTL = 30 * time.Minute
)

// authSessionTTLSecs is the TTL in seconds, returned to the client.
const authSessionTTLSecs = int(authSessionTTL / time.Second)

// sessionStore is the Redis side of the session set (fake in tests).
type sessionStore interface {
	// create mints a new session token and stores it with the sliding TTL.
	create(ctx context.Context) (string, error)
	// valid reports whether the token exists and, when it does, slides its TTL.
	valid(ctx context.Context, token string) (bool, error)
	// revoke deletes the token (logout).
	revoke(ctx context.Context, token string) error
}

type redisSessionStore struct{ rdb *goredis.Client }

// NewRedisSessionStore builds the Redis-backed session store.
func NewRedisSessionStore(rdb *goredis.Client) sessionStore { return redisSessionStore{rdb} }

// RegisterAuthRoutes adds /api/auth/{login,logout,renew,required} to the mux.
func RegisterAuthRoutes(mux *http.ServeMux, store sessionStore, pin string) {
	registerAuthRoutes(mux, store, pin)
}

func (s redisSessionStore) create(ctx context.Context) (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b[:])
	if err := s.rdb.Set(ctx, authSessionPrefix+token, "1", authSessionTTL).Err(); err != nil {
		return "", err
	}
	return token, nil
}

func (s redisSessionStore) valid(ctx context.Context, token string) (bool, error) {
	if token == "" {
		return false, nil
	}
	// Expire returns true only when the key exists; that both validates and
	// slides the TTL in one round trip.
	return s.rdb.Expire(ctx, authSessionPrefix+token, authSessionTTL).Result()
}

func (s redisSessionStore) revoke(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	return s.rdb.Del(ctx, authSessionPrefix+token).Err()
}

// bearerToken extracts the token from "Authorization: Bearer <token>".
func bearerToken(r *http.Request) string {
	return strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
}

// isPublicPath reports whether a path is reachable without a session.
func isPublicPath(p string) bool {
	switch {
	case p == "/api/auth/login", p == "/api/auth/logout", p == "/api/auth/required":
		return true
	case isWebAuthnPublicPath(p):
		return true
	case p == "/health" || strings.HasPrefix(p, "/healthz"):
		return true
	}
	return false
}

// AuthGate wraps next so every request but the public ones carries a valid
// session token. REST uses "Authorization: Bearer <token>"; /ws reads ?sid=.
// With pin empty, auth is off and everything passes.
func AuthGate(next http.Handler, store sessionStore, pin string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if pin == "" || r.Method == http.MethodOptions || isPublicPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		token := bearerToken(r)
		if r.URL.Path == "/ws" {
			token = strings.TrimSpace(r.URL.Query().Get("sid"))
		}

		ok, err := store.valid(r.Context(), token)
		if err != nil || !ok {
			SetCORS(w, r)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unauthorized"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// registerAuthRoutes adds the login/logout/renew/required endpoints.
func registerAuthRoutes(mux *http.ServeMux, store sessionStore, pin string) {
	// GET /api/auth/required — whether the gateway enforces auth.
	mux.HandleFunc("/api/auth/required", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"required": pin != ""})
	})

	// POST /api/auth/login {"password":"..."} -> {"token":...,"ttl":...}
	mux.HandleFunc("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodOptions:
			w.WriteHeader(http.StatusOK)
			return
		case http.MethodPost:
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if pin == "" {
			http.Error(w, "auth is off: set TG_ADMIN_PIN on the gateway", http.StatusForbidden)
			return
		}
		var body struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(body.Password)), []byte(pin)) != 1 {
			time.Sleep(500 * time.Millisecond) // slow down guessing
			http.Error(w, "wrong password", http.StatusUnauthorized)
			return
		}
		token, err := store.create(r.Context())
		if err != nil {
			http.Error(w, "session error", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"token": token, "ttl": authSessionTTLSecs})
	})

	// POST /api/auth/logout — revoke the bearer token.
	mux.HandleFunc("/api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		_ = store.revoke(r.Context(), bearerToken(r))
		w.WriteHeader(http.StatusNoContent)
	})

	// GET /api/auth/renew — validate + slide, for the client heartbeat. Gated by
	// AuthGate already, so reaching here means the token is valid and slid.
	mux.HandleFunc("/api/auth/renew", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]int{"ttl": authSessionTTLSecs})
	})
}
