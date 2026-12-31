package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIPCheckHandler(t *testing.T) {
	sent := 0
	var fail error
	pub := func(context.Context) error { sent++; return fail }
	do := func(h http.HandlerFunc, method string) int {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(method, "/api/broker/ipcheck", nil))
		return rec.Code
	}

	if c := do(makeIPCheckHandler(false, pub), http.MethodPost); c != http.StatusForbidden || sent != 0 {
		t.Fatalf("without the login: %d, sent %d", c, sent)
	}
	h := makeIPCheckHandler(true, pub)
	if c := do(h, http.MethodGet); c != http.StatusMethodNotAllowed || sent != 0 {
		t.Fatalf("GET: %d, sent %d", c, sent)
	}
	if c := do(h, http.MethodPost); c != http.StatusAccepted || sent != 1 {
		t.Fatalf("POST: %d, sent %d", c, sent)
	}
	if c := do(h, http.MethodPost); c != http.StatusTooManyRequests || sent != 1 {
		t.Fatalf("again at once: %d, sent %d", c, sent)
	}
	fail = errors.New("down")
	h = makeIPCheckHandler(true, pub)
	if c := do(h, http.MethodPost); c != http.StatusBadGateway {
		t.Fatalf("publish failure: %d", c)
	}
	fail = nil
	if c := do(h, http.MethodPost); c != http.StatusAccepted {
		t.Fatalf("a failed one must not block the next: %d", c)
	}
}
