package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	goredis "github.com/go-redis/redis/v8"
)

// WebAuthn fingerprint unlock (phase 2). A device already logged in with the
// PIN registers its platform authenticator (fingerprint / Face ID / Windows
// Hello); afterwards that device unlocks the dashboard with the fingerprint
// alone, minting the same Redis session a PIN login would. The PIN remains the
// fallback. We store only public credentials — the biometric never leaves the
// device. Credentials are durable: Redis is the source of truth, mirrored to
// MEGA (like the Telegram channel list) so a new VM restores them.

const (
	webauthnCredsKey   = "auth:webauthn:creds"      // Redis: JSON []webauthn.Credential
	webauthnRegPrefix  = "auth:webauthn:reg:"       // + session token -> ceremony SessionData
	webauthnLoginPref  = "auth:webauthn:login:"     // + ceremony id -> ceremony SessionData
	webauthnCeremonyTTL = 5 * time.Minute
)

// adminUser is the single dashboard identity. Its handle is a stable value so
// the same credentials keep working across restarts without persisting the id.
type adminUser struct {
	creds []webauthn.Credential
}

var adminHandle = func() []byte {
	h := sha256.Sum256([]byte("algo-dashboard-admin"))
	return h[:16]
}()

func (u *adminUser) WebAuthnID() []byte                         { return adminHandle }
func (u *adminUser) WebAuthnName() string                       { return "admin" }
func (u *adminUser) WebAuthnDisplayName() string                { return "Dashboard Admin" }
func (u *adminUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

// credDurable is the optional cross-VM mirror (MEGA). nil disables it.
type credDurable interface {
	load(ctx context.Context) ([]byte, error)      // nil,nil when none stored
	save(ctx context.Context, raw []byte) error
}

// credStore keeps the credential list in Redis, mirrored to a durable store.
type credStore struct {
	rdb     *goredis.Client
	mirror  credDurable
	mu      sync.Mutex
	loaded  bool
	creds   []webauthn.Credential
}

func (c *credStore) ensureLoaded(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded {
		return
	}
	c.loaded = true
	// Redis first.
	if raw, err := c.rdb.Get(ctx, webauthnCredsKey).Bytes(); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &c.creds)
		return
	}
	// Empty Redis (new VM): restore from the durable mirror.
	if c.mirror == nil {
		return
	}
	raw, err := c.mirror.load(ctx)
	if err != nil {
		log.Printf("[api_gateway] webauthn: mirror load failed: %v", err)
		return
	}
	if len(raw) == 0 {
		return
	}
	if err := json.Unmarshal(raw, &c.creds); err != nil {
		log.Printf("[api_gateway] webauthn: mirror parse failed: %v", err)
		return
	}
	_ = c.rdb.Set(ctx, webauthnCredsKey, raw, 0).Err()
}

func (c *credStore) list(ctx context.Context) []webauthn.Credential {
	c.ensureLoaded(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]webauthn.Credential, len(c.creds))
	copy(out, c.creds)
	return out
}

// put appends or replaces a credential by ID, then persists.
func (c *credStore) put(ctx context.Context, cred webauthn.Credential) error {
	c.ensureLoaded(ctx)
	c.mu.Lock()
	replaced := false
	for i := range c.creds {
		if string(c.creds[i].ID) == string(cred.ID) {
			c.creds[i] = cred
			replaced = true
			break
		}
	}
	if !replaced {
		c.creds = append(c.creds, cred)
	}
	raw, _ := json.Marshal(c.creds)
	c.mu.Unlock()
	return c.persist(ctx, raw)
}

// remove deletes a credential by its hex ID, then persists.
func (c *credStore) remove(ctx context.Context, hexID string) error {
	c.ensureLoaded(ctx)
	c.mu.Lock()
	kept := c.creds[:0]
	for _, cr := range c.creds {
		if hex.EncodeToString(cr.ID) != hexID {
			kept = append(kept, cr)
		}
	}
	c.creds = kept
	raw, _ := json.Marshal(c.creds)
	c.mu.Unlock()
	return c.persist(ctx, raw)
}

func (c *credStore) persist(ctx context.Context, raw []byte) error {
	if err := c.rdb.Set(ctx, webauthnCredsKey, raw, 0).Err(); err != nil {
		return err
	}
	if c.mirror != nil {
		if err := c.mirror.save(ctx, raw); err != nil {
			log.Printf("[api_gateway] webauthn: mirror save failed (kept in Redis): %v", err)
		}
	}
	return nil
}

// ── ceremony (SessionData) store in Redis ──

func saveCeremony(ctx context.Context, rdb *goredis.Client, key string, sd *webauthn.SessionData) error {
	raw, err := json.Marshal(sd)
	if err != nil {
		return err
	}
	return rdb.Set(ctx, key, raw, webauthnCeremonyTTL).Err()
}

func loadCeremony(ctx context.Context, rdb *goredis.Client, key string) (*webauthn.SessionData, error) {
	raw, err := rdb.Get(ctx, key).Bytes()
	if err != nil {
		return nil, err
	}
	var sd webauthn.SessionData
	if err := json.Unmarshal(raw, &sd); err != nil {
		return nil, err
	}
	rdb.Del(ctx, key) // one-shot
	return &sd, nil
}

// ── wiring ──

// webAuthnEnv reads the RP configuration.
func newWebAuthn() (*webauthn.WebAuthn, bool) {
	rpID := strings.TrimSpace(os.Getenv("WEBAUTHN_RP_ID"))
	if rpID == "" {
		rpID = "localhost"
	}
	origins := splitCSV(os.Getenv("WEBAUTHN_RP_ORIGINS"))
	if len(origins) == 0 {
		origins = []string{"http://localhost:5173", "http://localhost:9090"}
	}
	name := strings.TrimSpace(os.Getenv("WEBAUTHN_RP_NAME"))
	if name == "" {
		name = "Algo Dashboard"
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          rpID,
		RPDisplayName: name,
		RPOrigins:     origins,
	})
	if err != nil {
		log.Printf("[api_gateway] webauthn disabled: %v", err)
		return nil, false
	}
	log.Printf("[api_gateway] webauthn enabled: rpID=%s origins=%v", rpID, origins)
	return wa, true
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// isWebAuthnPublicPath reports the unlock endpoints reachable without a session.
func isWebAuthnPublicPath(p string) bool {
	switch p {
	case "/api/auth/webauthn/available",
		"/api/auth/webauthn/login/begin",
		"/api/auth/webauthn/login/finish":
		return true
	}
	return false
}

// RegisterWebAuthnRoutes wires fingerprint registration and unlock. session is
// the same store the PIN login uses, so a fingerprint unlock mints an identical
// session token.
func RegisterWebAuthnRoutes(mux *http.ServeMux, rdb *goredis.Client, session sessionStore) {
	wa, ok := newWebAuthn()
	if !ok {
		return
	}
	store := &credStore{rdb: rdb, mirror: newMegaCredStore()}

	writeJSON := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}

	// GET available: whether any device is registered (shows the unlock button).
	mux.HandleFunc("/api/auth/webauthn/available", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"available": len(store.list(r.Context())) > 0})
	})

	// GET devices (gated): list registered authenticators for management.
	mux.HandleFunc("/api/auth/webauthn/devices", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		type dev struct {
			ID      string `json:"id"`
			AddedAt string `json:"added_at,omitempty"`
		}
		out := []dev{}
		for _, c := range store.list(r.Context()) {
			out = append(out, dev{ID: hex.EncodeToString(c.ID)})
		}
		writeJSON(w, http.StatusOK, map[string]any{"devices": out})
	})

	// POST devices/remove?id=<hex> (gated).
	mux.HandleFunc("/api/auth/webauthn/devices/remove", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			http.Error(w, "missing id", http.StatusBadRequest)
			return
		}
		if err := store.remove(r.Context(), id); err != nil {
			http.Error(w, "remove failed", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// POST register/begin (gated): the caller already holds a PIN session.
	mux.HandleFunc("/api/auth/webauthn/register/begin", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		user := &adminUser{creds: store.list(r.Context())}
		// Exclude already-registered credentials so one device enrolls once.
		var excl []protocol.CredentialDescriptor
		for _, c := range user.creds {
			excl = append(excl, c.Descriptor())
		}
		creation, sd, err := wa.BeginRegistration(
			user,
			webauthn.WithExclusions(excl),
			webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
				AuthenticatorAttachment: protocol.Platform,
				UserVerification:        protocol.VerificationRequired,
				ResidentKey:             protocol.ResidentKeyRequirementPreferred,
			}),
			webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		)
		if err != nil {
			http.Error(w, "begin registration failed", http.StatusInternalServerError)
			return
		}
		tok := bearerToken(r)
		if err := saveCeremony(r.Context(), rdb, webauthnRegPrefix+tok, sd); err != nil {
			http.Error(w, "ceremony store failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, creation)
	})

	// POST register/finish (gated): body is the attestation; appends the device.
	mux.HandleFunc("/api/auth/webauthn/register/finish", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		tok := bearerToken(r)
		sd, err := loadCeremony(r.Context(), rdb, webauthnRegPrefix+tok)
		if err != nil {
			http.Error(w, "no registration in progress", http.StatusBadRequest)
			return
		}
		user := &adminUser{creds: store.list(r.Context())}
		cred, err := wa.FinishRegistration(user, *sd, r)
		if err != nil {
			log.Printf("[api_gateway] webauthn finish registration: %v", err)
			http.Error(w, "registration failed", http.StatusBadRequest)
			return
		}
		if err := store.put(r.Context(), *cred); err != nil {
			http.Error(w, "save failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": hex.EncodeToString(cred.ID)})
	})

	// POST login/begin (public): start an unlock ceremony.
	mux.HandleFunc("/api/auth/webauthn/login/begin", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		creds := store.list(r.Context())
		if len(creds) == 0 {
			http.Error(w, "no registered device", http.StatusNotFound)
			return
		}
		user := &adminUser{creds: creds}
		assertion, sd, err := wa.BeginLogin(user)
		if err != nil {
			http.Error(w, "begin login failed", http.StatusInternalServerError)
			return
		}
		cid := randomToken()
		if err := saveCeremony(r.Context(), rdb, webauthnLoginPref+cid, sd); err != nil {
			http.Error(w, "ceremony store failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"cid": cid, "options": assertion})
	})

	// POST login/finish?cid=<id> (public): verify the assertion, mint a session.
	mux.HandleFunc("/api/auth/webauthn/login/finish", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		cid := strings.TrimSpace(r.URL.Query().Get("cid"))
		sd, err := loadCeremony(r.Context(), rdb, webauthnLoginPref+cid)
		if err != nil {
			http.Error(w, "no login in progress", http.StatusBadRequest)
			return
		}
		user := &adminUser{creds: store.list(r.Context())}
		cred, err := wa.FinishLogin(user, *sd, r)
		if err != nil {
			log.Printf("[api_gateway] webauthn finish login: %v", err)
			http.Error(w, "unlock failed", http.StatusUnauthorized)
			return
		}
		// Persist the updated sign count / clone-warning flag.
		_ = store.put(r.Context(), *cred)
		token, err := session.create(r.Context())
		if err != nil {
			http.Error(w, "session error", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"token": token, "ttl": authSessionTTLSecs})
	})
}

// randomToken returns a 32-byte hex token (shared shape with session tokens).
func randomToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
