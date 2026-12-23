package gateway

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"sync"
	"time"

	"trading-systemv1/pkg/smartconnect"
)

// brokerLatencyEvery is the shortest time between two probes: each one is
// a handful of real requests to Angel's API.
const brokerLatencyEvery = 10 * time.Second

// latencyProber is the Angel client as the probe sees it.
type latencyProber interface {
	LatencyProbe(ctx context.Context, n int) smartconnect.ProbeResult
}

// brokerLatency runs and remembers the dashboard's "Check Angel latency"
// probe. Read-only: it sends GETs on the warm route and never an order.
type brokerLatency struct {
	client func() latencyProber // the live client, nil when there is none

	mu      sync.Mutex
	last    *smartconnect.ProbeResult
	lastRun time.Time
	running bool
}

func newBrokerLatency(svc *AccountService) *brokerLatency {
	return &brokerLatency{client: func() latencyProber {
		if svc.sessionManager != nil {
			if c := svc.sessionManager.GetClient(); c != nil {
				return c
			}
			return nil
		}
		if svc.client != nil {
			return svc.client
		}
		return nil
	}}
}

// makeBrokerLatencyHandler: GET returns the last result (null before the
// first run); POST runs a probe and returns it, 429 with the last result
// when one ran in the last 10 s or is still running.
func makeBrokerLatencyHandler(b *brokerLatency) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodOptions:
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b.mu.Lock()
			last := b.last
			b.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"result": last})
		case http.MethodPost:
			c := b.client()
			if c == nil {
				http.Error(w, "no Angel session on the gateway", http.StatusServiceUnavailable)
				return
			}
			b.mu.Lock()
			if b.running || time.Since(b.lastRun) < brokerLatencyEvery {
				last := b.last
				b.mu.Unlock()
				w.WriteHeader(http.StatusTooManyRequests)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "a check ran a moment ago, wait 10 s", "result": last})
				return
			}
			b.running, b.lastRun = true, time.Now()
			b.mu.Unlock()

			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			res := c.LatencyProbe(ctx, 5)

			b.mu.Lock()
			b.running, b.last = false, &res
			b.mu.Unlock()
			log.Printf("[gateway] Angel latency check: cold %.0f ms, reused avg %.0f ms p95 %.0f ms, %d errors", res.Cold.TotalMS, res.AvgMS, res.P95MS, res.Errors)
			_ = json.NewEncoder(w).Encode(map[string]any{"result": res})
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	}
}
