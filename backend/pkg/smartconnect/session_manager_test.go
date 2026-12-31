package smartconnect

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	loginOK = iota
	loginHangs
	loginRateLimited
	loginRefused
	profileHangs
)

// sessionServer is a fake Angel whose login behaviour the test switches.
func sessionServer(t *testing.T) (*SessionManager, *atomic.Int32) {
	t.Helper()
	mode := &atomic.Int32{}
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		login := strings.Contains(r.URL.Path, "loginByPassword")
		m := mode.Load()
		if (login && m == loginHangs) || (!login && m == profileHangs) {
			<-release
			return
		}
		switch {
		case login && m == loginRateLimited:
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte("Access denied because of exceeding access rate"))
		case login && m == loginRefused:
			w.Write([]byte(`{"status":false,"message":"Invalid totp","errorcode":"AB1050","data":null}`))
		case login:
			w.Write([]byte(`{"status":true,"data":{"jwtToken":"jwt","refreshToken":"secret-refresh","feedToken":"feed"}}`))
		default:
			w.Write([]byte(`{"status":true,"data":{"clientcode":"C1"}}`))
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })

	sm := NewSessionManager("key", "C1", "pw", "JBSWY3DPEHPK3PXP", false)
	t.Cleanup(sm.Stop)
	sm.client = testClient(srv.URL, 100*time.Millisecond)
	if err := sm.Login(); err != nil {
		t.Fatalf("first login: %v", err)
	}
	return sm, mode
}

func setAge(sm *SessionManager, age time.Duration) {
	sm.mu.Lock()
	sm.lastRefresh = time.Now().Add(-age)
	sm.mu.Unlock()
}

func wantSession(t *testing.T, sm *SessionManager, valid bool, kind string) {
	t.Helper()
	info := sm.GetSessionInfo()
	if info["valid"] != valid || info["last_error_kind"] != kind {
		t.Fatalf("valid=%v kind=%v error=%v, want valid=%v kind=%q",
			info["valid"], info["last_error_kind"], info["last_error"], valid, kind)
	}
	if (kind != "") != (info["last_error"] != "" && info["failing_since"] != "") {
		t.Fatalf("error and since must be set exactly when a kind is: %v", info)
	}
	b, _ := json.Marshal(info)
	if s := string(b); strings.Contains(s, "secret") || strings.Contains(s, "http") {
		t.Fatalf("session info leaks a URL or token: %s", s)
	}
}

func TestRefresh_NoAnswerKeepsYoungSession(t *testing.T) {
	sm, mode := sessionServer(t)
	mode.Store(loginHangs)
	setAge(sm, 21*time.Minute)
	if err := sm.RefreshSession(); err == nil {
		t.Fatal("refresh must report the timeout")
	}
	wantSession(t, sm, true, SessionErrUnreachable)
	if sm.IsHealthy() {
		t.Fatal("a session whose login gets no answer is not healthy")
	}
}

func TestRefresh_NoAnswerPastLifetimeIsInvalid(t *testing.T) {
	sm, mode := sessionServer(t)
	mode.Store(loginHangs)
	setAge(sm, 31*time.Minute)
	_ = sm.RefreshSession()
	wantSession(t, sm, false, SessionErrUnreachable)
}

func TestRefresh_ProfileTimeoutHidesRefreshToken(t *testing.T) {
	sm, mode := sessionServer(t)
	mode.Store(profileHangs)
	setAge(sm, 21*time.Minute)
	if err := sm.RefreshSession(); err == nil {
		t.Fatal("want an error")
	}
	wantSession(t, sm, true, SessionErrUnreachable)
}

func TestRefresh_RateLimitKeepsSession(t *testing.T) {
	sm, mode := sessionServer(t)
	mode.Store(loginRateLimited)
	setAge(sm, 21*time.Minute)
	_ = sm.RefreshSession()
	wantSession(t, sm, true, SessionErrRateLimited)
}

func TestRefresh_RefusalInvalidatesAtOnce(t *testing.T) {
	sm, mode := sessionServer(t)
	mode.Store(loginRefused)
	setAge(sm, 21*time.Minute)
	_ = sm.RefreshSession()
	wantSession(t, sm, false, SessionErrRefused)
	if msg, _ := sm.GetSessionInfo()["last_error"].(string); !strings.Contains(msg, "Invalid totp") {
		t.Fatalf("Angel's reason missing: %q", msg)
	}
}

func TestRefresh_BreakerOpensAfterThreeAndLifetimeStillEnds(t *testing.T) {
	sm, mode := sessionServer(t)
	mode.Store(loginHangs)
	setAge(sm, 21*time.Minute)
	for i := 0; i < 3; i++ {
		_ = sm.RefreshSession()
	}
	if sm.GetSessionInfo()["circuit_breaker_open"] != true {
		t.Fatal("breaker must open after three failures")
	}
	wantSession(t, sm, true, SessionErrUnreachable)
	setAge(sm, 31*time.Minute) // no login is tried while the breaker is open
	wantSession(t, sm, false, SessionErrUnreachable)
}

func TestRefresh_SuccessClearsError(t *testing.T) {
	sm, mode := sessionServer(t)
	mode.Store(loginHangs)
	_ = sm.RefreshSession()
	mode.Store(loginOK)
	if err := sm.RefreshSession(); err != nil {
		t.Fatal(err)
	}
	wantSession(t, sm, true, "")
	if !sm.IsHealthy() {
		t.Fatal("must be healthy again")
	}
}

// Angel itself said the token is bad: a login that then gets no answer must
// not make the dead session look valid.
func TestExecute_RejectedTokenStaysInvalidWhenLoginTimesOut(t *testing.T) {
	sm, mode := sessionServer(t)
	mode.Store(loginHangs)
	_, err := sm.executeWithRetry(func() (map[string]any, error) {
		return nil, &rejected{}
	})
	if err == nil {
		t.Fatal("want an error")
	}
	wantSession(t, sm, false, SessionErrUnreachable)
}

type rejected struct{}

func (*rejected) Error() string { return "TokenException: Invalid Token" }
