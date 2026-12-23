package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"trading-systemv1/pkg/smartconnect"
)

type fakeProber struct{ calls int }

func (f *fakeProber) LatencyProbe(context.Context, int) smartconnect.ProbeResult {
	f.calls++
	return smartconnect.ProbeResult{Route: "api.user.profile", AvgMS: 80, Requests: 6}
}

func TestBrokerLatencyHandler(t *testing.T) {
	fp := &fakeProber{}
	b := &brokerLatency{client: func() latencyProber { return fp }}
	h := makeBrokerLatencyHandler(b)
	do := func(method string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest(method, "/api/broker/latency", nil))
		return w
	}
	if w := do(http.MethodGet); w.Code != 200 || !strings.Contains(w.Body.String(), `"result":null`) {
		t.Fatalf("first GET %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPost); w.Code != 200 || !strings.Contains(w.Body.String(), `"reused_avg_ms":80`) {
		t.Fatalf("POST %d %s", w.Code, w.Body)
	}
	if w := do(http.MethodPost); w.Code != http.StatusTooManyRequests || fp.calls != 1 {
		t.Fatalf("second POST %d calls %d", w.Code, fp.calls)
	}
	if w := do(http.MethodGet); !strings.Contains(w.Body.String(), `"reused_avg_ms":80`) {
		t.Fatalf("GET after run %s", w.Body)
	}
	if w := do(http.MethodDelete); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE %d", w.Code)
	}
}

func TestBrokerLatencyNoSession(t *testing.T) {
	b := &brokerLatency{client: func() latencyProber { return nil }}
	w := httptest.NewRecorder()
	makeBrokerLatencyHandler(b)(w, httptest.NewRequest(http.MethodPost, "/api/broker/latency", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("code %d", w.Code)
	}
}
