package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// ipCheckEvery is the shortest time between two tests.
const ipCheckEvery = 10 * time.Second

// makeIPCheckHandler handles POST /api/broker/ipcheck: it asks stratengine,
// which sends the real orders, to test whether Angel takes order requests
// from the server's IP. No order is sent. The result comes with the order
// state (ServerIPSnapshot.Test). loginOn: the gateway has TG_ADMIN_PIN, so
// AuthGate let only a logged-in user through.
func makeIPCheckHandler(loginOn bool, publish func(ctx context.Context) error) http.HandlerFunc {
	var mu sync.Mutex
	var last time.Time
	return func(w http.ResponseWriter, r *http.Request) {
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
		if !loginOn {
			http.Error(w, "the test needs the dashboard login (TG_ADMIN_PIN)", http.StatusForbidden)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if !last.IsZero() && time.Since(last) < ipCheckEvery {
			http.Error(w, "a test ran a moment ago, wait 10 seconds", http.StatusTooManyRequests)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := publish(ctx); err != nil {
			http.Error(w, "publish failed", http.StatusBadGateway)
			return
		}
		last = time.Now()
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "sent"})
	}
}
