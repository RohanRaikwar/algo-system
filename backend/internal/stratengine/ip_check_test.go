package stratengine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"trading-systemv1/internal/metrics"
	"trading-systemv1/pkg/smartconnect"
)

// fakeCanceller answers a cancel and remembers what was asked.
type fakeCanceller struct {
	res map[string]any
	err error
	ids []string

	warmFor, answerIn time.Duration
}

func (f *fakeCanceller) WarmOnce() bool {
	time.Sleep(f.warmFor)
	f.ids = append(f.ids, "warm")
	return true
}

func (f *fakeCanceller) CancelOrder(id, variety string) (map[string]any, error) {
	time.Sleep(f.answerIn)
	f.ids = append(f.ids, id+"/"+variety)
	return f.res, f.err
}

func angelSays(msg string) map[string]any {
	return map[string]any{"status": false, "message": msg, "errorcode": "AB1000"}
}

func TestReadIPAnswer(t *testing.T) {
	for _, c := range []struct {
		name string
		res  map[string]any
		err  error
		want string
	}{
		{"order not found", angelSays("Order not found"), nil, metrics.IPAccepted},
		{"invalid order id", angelSays("Invalid Order ID"), nil, metrics.IPAccepted},
		{"order does not exist", angelSays("The order does not exist."), nil, metrics.IPAccepted},
		{"ip not registered", angelSays("Request from an unregistered IP"), nil, metrics.IPRefused},
		{"ip wins over order", angelSays("Order rejected: invalid IP address"), nil, metrics.IPRefused},
		{"ip in an error", nil, errors.New("OrderException: static IP mismatch"), metrics.IPRefused},
		{"unknown text", angelSays("Something went wrong"), nil, metrics.IPUnclear},
		{"ip inside a word", angelSays("Invalid script"), nil, metrics.IPUnclear},
		{"session", angelSays("Invalid Token"), nil, metrics.IPUnclear},
		{"order text without a verdict", angelSays("Order service busy"), nil, metrics.IPUnclear},
		{"timeout", nil, fmt.Errorf("%w: Client.Timeout exceeded", smartconnect.ErrOutcomeUnknown), metrics.IPUnclear},
		{"network text naming an ip", nil, fmt.Errorf("%w: dial tcp: lookup ip failed", smartconnect.ErrOutcomeUnknown), metrics.IPUnclear},
		{"success is no proof", map[string]any{"status": true, "message": "SUCCESS"}, nil, metrics.IPUnclear},
		{"empty", nil, nil, metrics.IPUnclear},
	} {
		got, msg := readIPAnswer(c.res, c.err)
		if got != c.want || msg == "" {
			t.Errorf("%s: %q (%q), want %q", c.name, got, msg, c.want)
		}
	}
}

// Only a cancel of order id 0 is sent, at most once in 10 seconds.
func TestIPCheckSendsOnlyAFakeCancel(t *testing.T) {
	svc := &Service{}
	svc.serverIP.note("198.51.100.9", nil, "", pendNow)
	f := &fakeCanceller{res: angelSays("Order not found")}
	svc.checkAngelIP(context.Background(), f, pendNow)
	svc.checkAngelIP(context.Background(), f, pendNow.Add(5*time.Second))
	if len(f.ids) != 2 || f.ids[0] != "warm" || f.ids[1] != "0/NORMAL" {
		t.Fatalf("sent %v", f.ids)
	}
	got := svc.serverIP.snapshot("").Test
	if got == nil || got.Result != metrics.IPAccepted || got.IP != "198.51.100.9" || got.Message != "Order not found" || got.At == "" {
		t.Fatalf("result %+v", got)
	}
	f.res = angelSays("Invalid IP")
	svc.checkAngelIP(context.Background(), f, pendNow.Add(11*time.Second))
	if r := svc.serverIP.snapshot("").Test; len(f.ids) != 4 || r.Result != metrics.IPRefused {
		t.Fatalf("second test: sent %v, result %+v", f.ids, r)
	}
}

// The time shown is the cancel's alone: opening the connection is not in it.
func TestIPCheckMeasuresTheAnswer(t *testing.T) {
	svc := &Service{}
	f := &fakeCanceller{res: angelSays("Order not found"), warmFor: 300 * time.Millisecond, answerIn: 20 * time.Millisecond}
	svc.checkAngelIP(context.Background(), f, pendNow)
	if ms := svc.serverIP.snapshot("").Test.MS; ms < 20 || ms >= 300 {
		t.Fatalf("measured %.1f ms, want the 20 ms answer without the 300 ms warm-up", ms)
	}
	// No answer from Angel: no time to show.
	f.res, f.err = nil, fmt.Errorf("%w: timeout", smartconnect.ErrOutcomeUnknown)
	svc.checkAngelIP(context.Background(), f, pendNow.Add(time.Minute))
	if ms := svc.serverIP.snapshot("").Test.MS; ms != 0 {
		t.Fatalf("measured %.1f ms without an answer", ms)
	}
}

func TestIPCheckWithoutSession(t *testing.T) {
	svc := &Service{}
	svc.checkAngelIP(context.Background(), nil, pendNow)
	if r := svc.serverIP.snapshot("").Test; r == nil || r.Result != metrics.IPUnclear || r.Message != "no Angel login on the server" {
		t.Fatalf("result %+v", r)
	}
	if svc.ipCheckClient() != nil {
		t.Fatal("a client without a session")
	}
}
