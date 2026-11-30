package smartconnect

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// WarmOnce must call a real API route with the API headers (the bare host
// is rejected by Angel's firewall with Connection: close) and leave the
// connection pooled for the next request.
func TestWarmOnceKeepsConnection(t *testing.T) {
	var conns atomic.Int32
	var path, key atomic.Value
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		key.Store(r.Header.Get("X-PrivateKey"))
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":false}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	sc := NewSmartConnect(Config{APIKey: "k", RootURL: srv.URL, DisableSSL: true,
		ClientPublicIP: "1.1.1.1", ClientLocalIP: "10.0.0.1", ClientMAC: "00:00:00:00:00:00"})
	for range 3 {
		if !sc.WarmOnce() {
			t.Fatal("warm failed")
		}
	}
	if got := path.Load(); got != routes[warmRoute] {
		t.Fatalf("path %v, want %s", got, routes[warmRoute])
	}
	if key.Load() != "k" {
		t.Fatal("API headers not sent")
	}
	if n := conns.Load(); n != 1 {
		t.Fatalf("%d connections, want 1 reused", n)
	}
}

func TestWarmOnceReportsClosedConnection(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		w.Write([]byte("Request Rejected"))
	}))
	defer srv.Close()
	sc := NewSmartConnect(Config{APIKey: "k", RootURL: srv.URL, DisableSSL: true,
		ClientPublicIP: "1.1.1.1", ClientLocalIP: "10.0.0.1", ClientMAC: "00:00:00:00:00:00"})
	if sc.WarmOnce() {
		t.Fatal("closed connection reported as kept")
	}
}
