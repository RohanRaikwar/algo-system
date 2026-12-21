package stratengine

import (
	"errors"
	"testing"

	"trading-systemv1/pkg/smartconnect"
)

// One login per client per minute, whatever the number of callers.
func TestRefreshGreekSessionRateLimited(t *testing.T) {
	svc := &Service{}
	logins := 0
	svc.greekLogin = func(*smartconnect.SmartConnect) error { logins++; return nil }
	a := smartconnect.NewSmartConnect(smartconnect.Config{})
	b := smartconnect.NewSmartConnect(smartconnect.Config{})
	for i := 0; i < 3; i++ {
		if err := svc.refreshGreekSession(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.refreshGreekSession(b); err != nil {
		t.Fatal(err)
	}
	if logins != 2 {
		t.Fatalf("logins = %d, want 1 per client", logins)
	}

	failing := &Service{greekLogin: func(*smartconnect.SmartConnect) error { return errors.New("blocked") }}
	if err := failing.refreshGreekSession(a); err == nil {
		t.Fatal("want login error")
	}
	if err := failing.refreshGreekSession(a); err == nil {
		t.Fatal("throttled call must repeat the last error")
	}
}
