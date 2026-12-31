package stratengine

import (
	"context"
	"errors"
	"testing"
	"time"
)

func ipCheck(t *testing.T, w *serverIPWatch, registered, ip string, err error, at time.Time) string {
	t.Helper()
	return w.note(ip, err, registered, at)
}

// The address is reported once when it does not match the registered one,
// and once more when it changes; the same reading stays quiet.
func TestServerIPAlerts(t *testing.T) {
	w := &serverIPWatch{}
	at := pendNow
	if a := ipCheck(t, w, "203.0.113.7", "203.0.113.7", nil, at); a != "" {
		t.Fatalf("matching IP alerted: %q", a)
	}
	if a := ipCheck(t, w, "203.0.113.7", "198.51.100.9", nil, at.Add(time.Minute)); a == "" {
		t.Fatal("changed IP not reported")
	}
	if a := ipCheck(t, w, "203.0.113.7", "198.51.100.9", nil, at.Add(2*time.Minute)); a != "" {
		t.Fatalf("reported twice: %q", a)
	}
	s := w.snapshot("203.0.113.7")
	if s.IP != "198.51.100.9" || s.Previous != "203.0.113.7" || s.Registered != "203.0.113.7" || s.Matches() {
		t.Fatalf("snapshot %+v", s)
	}
	if a := ipCheck(t, w, "203.0.113.7", "203.0.113.7", nil, at.Add(3*time.Minute)); a != "" {
		t.Fatalf("back on the registered IP alerted: %q", a)
	}
}

func TestServerIPMismatchAtStart(t *testing.T) {
	w := &serverIPWatch{}
	if a := ipCheck(t, w, "203.0.113.7", "198.51.100.9", nil, pendNow); a == "" {
		t.Fatal("mismatch at start not reported")
	}
	// Nothing registered in the settings: nothing to compare with.
	if a := ipCheck(t, &serverIPWatch{}, "", "198.51.100.9", nil, pendNow); a != "" {
		t.Fatalf("alerted without a registered IP: %q", a)
	}
}

// A failed or senseless lookup keeps the last good address.
func TestServerIPFailedLookup(t *testing.T) {
	w := &serverIPWatch{}
	ipCheck(t, w, "", "198.51.100.9", nil, pendNow)
	for _, bad := range []struct {
		ip  string
		err error
	}{{"", errors.New("timeout")}, {"<html>busy</html>", nil}, {"10.0.0.4", nil}} {
		if a := ipCheck(t, w, "", bad.ip, bad.err, pendNow.Add(time.Minute)); a != "" {
			t.Fatalf("%q alerted: %q", bad.ip, a)
		}
		s := w.snapshot("")
		if s.IP != "198.51.100.9" || s.Error == "" || s.Previous != "" {
			t.Fatalf("%q: snapshot %+v", bad.ip, s)
		}
	}
}

// The last address outlives a restart, so a move to another IP is seen.
func TestServerIPSurvivesRestart(t *testing.T) {
	svc := pendService(t, nil, pendNow)
	ctx := context.Background()
	svc.checkServerIP(ctx, func() (string, error) { return " 198.51.100.9\n", nil }, pendNow)
	b := &Service{redisWriter: svc.redisWriter}
	b.loadServerIP(ctx)
	b.checkServerIP(ctx, func() (string, error) { return "198.51.100.20", nil }, pendNow.Add(time.Hour))
	if s := b.serverIP.snapshot(""); s.IP != "198.51.100.20" || s.Previous != "198.51.100.9" {
		t.Fatalf("snapshot %+v", s)
	}
}
