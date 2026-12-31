package stratengine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/metrics"
	"trading-systemv1/internal/model"
	"trading-systemv1/pkg/smartconnect"
)

// Angel takes API orders only from the static IP registered for the app.
// This process sends the orders, so it looks up the address its requests
// leave from and shows it on the dashboard's Real orders card. Display and
// alerts only: no order is ever held back by it.

const (
	serverIPEvery      = 5 * time.Minute
	serverIPAlertEvery = time.Hour // a host with several outgoing IPs would alert on each check
)

type serverIPWatch struct {
	mu        sync.Mutex
	cur       metrics.ServerIPSnapshot
	alertedAt time.Time
	pending   string    // alert kept until real orders are on
	testedAt  time.Time // last test with Angel (ip_check.go)
}

// registeredIP is the address the user registered with Angel, as set on
// this server; "" when not set.
func registeredIP() string { return strings.TrimSpace(os.Getenv("ANGEL_CLIENT_PUBLIC_IP")) }

// parseServerIP accepts only an address on the internet.
func parseServerIP(raw string) (string, error) {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("the lookup returned no IP address")
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return "", fmt.Errorf("the lookup returned the private address %s", ip)
	}
	return ip.String(), nil
}

// note records one lookup and returns the alert to send, "" for none. A
// failed lookup keeps the last address.
func (w *serverIPWatch) note(raw string, err error, registered string, now time.Time) string {
	ip := ""
	if err == nil {
		ip, err = parseServerIP(raw)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.cur.Error = err.Error()
		return ""
	}
	old := w.cur.IP
	w.cur.IP, w.cur.Error, w.cur.CheckedAt = ip, "", now.UTC().Format(time.RFC3339)
	if old != "" && old != ip {
		w.cur.Previous, w.cur.ChangedAt = old, w.cur.CheckedAt
	}
	if ip == registered {
		w.pending = ""
		return ""
	}
	if ip == old || (old == "" && registered == "") || (!w.alertedAt.IsZero() && now.Sub(w.alertedAt) < serverIPAlertEvery) {
		return ""
	}
	w.alertedAt = now
	msg := fmt.Sprintf("This server's IP is now %s", ip)
	if old != "" {
		msg += fmt.Sprintf(" (before: %s)", old)
	}
	if registered != "" {
		msg += fmt.Sprintf(", not the registered %s", registered)
	}
	return msg + ". Angel may refuse real orders, exits included, until this IP is registered in the SmartAPI app."
}

func (w *serverIPWatch) snapshot(registered string) metrics.ServerIPSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.cur
	s.Registered = registered
	return s
}

// loadServerIP brings back the address of the last run, so a move to
// another IP is noticed after a restart.
func (svc *Service) loadServerIP(ctx context.Context) {
	if svc.redisWriter == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := svc.redisWriter.Client().Get(ctx, model.ServerIPKey).Bytes()
	if err != nil {
		return
	}
	var s metrics.ServerIPSnapshot
	if json.Unmarshal(raw, &s) == nil {
		svc.serverIP.mu.Lock()
		svc.serverIP.cur = s
		svc.serverIP.mu.Unlock()
	}
}

// checkServerIP looks the address up once. An alert found while everything
// is paper waits until real orders are on.
func (svc *Service) checkServerIP(ctx context.Context, lookup func() (string, error), now time.Time) {
	raw, err := lookup()
	registered := registeredIP()
	w := &svc.serverIP
	alert := w.note(raw, err, registered, now)
	w.mu.Lock()
	if alert != "" {
		w.pending = alert
	}
	send := ""
	if svc.liveOn() || svc.live.want.Load() {
		send, w.pending = w.pending, ""
	}
	w.mu.Unlock()
	if alert != "" {
		log.Printf("[stratengine] ⚠️  %s", alert)
	}
	if send != "" {
		svc.operatorAlert(send)
	}
	if err == nil {
		svc.saveServerIP(ctx)
	}
}

// saveServerIP keeps the address and its last test over a restart.
func (svc *Service) saveServerIP(ctx context.Context) {
	if svc.redisWriter == nil {
		return
	}
	b, err := json.Marshal(svc.serverIP.snapshot(registeredIP()))
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := svc.redisWriter.Client().Set(ctx, model.ServerIPKey, b, 0).Err(); err != nil {
		log.Printf("[stratengine] server IP not saved: %v", err)
	}
}

func (svc *Service) serverIPLoop(ctx context.Context) {
	svc.loadServerIP(ctx)
	t := time.NewTicker(serverIPEvery)
	defer t.Stop()
	for {
		svc.checkServerIP(ctx, smartconnect.GetPublicIP, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
