package smartconnect

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func probeClient(url string) *SmartConnect {
	return NewSmartConnect(Config{APIKey: "secret-key", AccessToken: "secret-token", RootURL: url, DisableSSL: true,
		ClientPublicIP: "1.1.1.1", ClientLocalIP: "10.0.0.1", ClientMAC: "00:00:00:00:00:00"})
}

func TestLatencyProbeColdThenReused(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

	sc := probeClient(srv.URL)
	r := sc.LatencyProbe(context.Background(), 4)
	if r.Requests != 5 || r.Errors != 0 || len(r.Reused) != 4 {
		t.Fatalf("result %+v", r)
	}
	if r.Cold.Reused || r.Cold.TotalMS <= 0 || r.Cold.ConnectMS <= 0 {
		t.Fatalf("cold step %+v", r.Cold)
	}
	// One connection for the cold request, one pooled for all reused ones.
	if got := conns.Load(); got != 2 {
		t.Fatalf("connections %d, want 2", got)
	}
	for i, s := range r.Reused[1:] {
		if !s.Reused {
			t.Fatalf("reused request %d did not reuse the connection", i+1)
		}
	}
	if r.MinMS <= 0 || r.AvgMS < r.MinMS || r.P95MS < r.MinMS || r.MaxMS < r.P95MS {
		t.Fatalf("stats %+v", r)
	}
}

func TestLatencyProbeCountsErrorsAndHidesSecrets(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	sc := probeClient(srv.URL)
	srv.Close() // every request now fails
	r := sc.LatencyProbe(context.Background(), 2)
	if r.Errors != 3 || r.AvgMS != 0 {
		t.Fatalf("errors %d avg %v", r.Errors, r.AvgMS)
	}
	b := strings.ToLower(r.Cold.Error)
	if strings.Contains(b, "secret") {
		t.Fatalf("secret in %q", b)
	}
}

func TestLatencyProbeNamesTheFailedStage(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	// Accepts TCP, never speaks TLS.
	mute, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mute.Close()

	hang := func(ctx context.Context, network, addr string) (net.Conn, error) {
		tr := httptrace.ContextClientTrace(ctx)
		tr.ConnectStart(network, addr)
		<-ctx.Done()
		tr.ConnectDone(network, addr, ctx.Err())
		return nil, ctx.Err()
	}
	for _, tc := range []struct {
		name, url, want string
		dial            func(context.Context, string, string) (net.Conn, error)
	}{
		{"connect", "https://127.0.0.1:1", "TCP connect timed out", hang},
		{"tls", "https://" + mute.Addr().String(), "TLS handshake timed out", nil},
		{"reply", srv.URL, "no reply in time", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := probeClient(tc.url)
			sc.httpClient = &http.Client{Timeout: 150 * time.Millisecond, Transport: &http.Transport{
				DialContext: tc.dial, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
			s := sc.probeOnce(context.Background(), sc.httpClient)
			if s.Error != tc.want {
				t.Fatalf("error %q, want %q", s.Error, tc.want)
			}
			if tc.name == "connect" && s.ConnectMS != 0 {
				t.Fatalf("connect time %v for a connection never made", s.ConnectMS)
			}
		})
	}
}
