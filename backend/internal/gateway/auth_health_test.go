package gateway

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// The deploy scripts check the gateway with a plain curl, so they must use a
// path that needs no login: /api/config made a good deploy look failed.
func TestDeployHealthChecksNeedNoLogin(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, f := range []string{"../../../deploy/deploy-production.sh", "../../../deploy/backend/deploy.sh", "../../../.github/workflows/deploy.yml"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, part := range strings.Split(string(b), "curl -sf http://localhost:9090")[1:] {
			path := strings.FieldsFunc(part, func(r rune) bool { return r == ' ' || r == '"' || r == '\n' })[0]
			n++
			rec := httptest.NewRecorder()
			AuthGate(ok, redisSessionStore{}, "1234").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusOK {
				t.Errorf("%s checks %s: %d without a login", f, path, rec.Code)
			}
		}
		if n == 0 {
			t.Errorf("%s: no gateway check found", f)
		}
	}
}
