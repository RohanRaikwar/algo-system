package stratengine

import (
	"context"
	"errors"
	"log"
	"regexp"
	"strings"
	"time"

	"trading-systemv1/internal/metrics"
	"trading-systemv1/internal/model"
	"trading-systemv1/pkg/smartconnect"
)

// The dashboard's "Test with Angel": does Angel take order requests from
// this server's IP? Angel checks the address only on place, modify and
// cancel, so the test cancels an order that does not exist. Nothing is
// placed or changed, and the executor (breaker, limiter) is not involved.

const (
	ipCheckOrderID = "0" // no order has this id
	ipCheckEvery   = 10 * time.Second
	ipCheckMsgMax  = 200
)

// orderCanceller is all the test may do with the Angel client. WarmOnce is
// a read-only call that opens the connection, as keep-warm does for orders.
type orderCanceller interface {
	WarmOnce() bool
	CancelOrder(orderID, variety string) (map[string]any, error)
}

var (
	reIPWord  = regexp.MustCompile(`(?i)\bips?\b`)
	reNoOrder = regexp.MustCompile(`(?i)\border\b.*(not found|does not exist|doesn't exist|not exist)|(invalid|incorrect|no such)\s+order(\s*(id|no|number)\b|\s*$)`)
)

// readIPAnswer turns Angel's answer to the cancel into a result and the
// words to show. Only an answer about the order id proves the address was
// taken; anything unknown is unclear.
func readIPAnswer(res map[string]any, err error) (result, msg string) {
	msg, _ = res["message"].(string)
	msg = strings.TrimSpace(msg)
	if err != nil && msg == "" {
		msg = err.Error()
	}
	if msg == "" {
		msg = "empty answer"
	}
	if r := []rune(msg); len(r) > ipCheckMsgMax {
		msg = string(r[:ipCheckMsgMax]) + "…"
	}
	ok, _ := res["status"].(bool)
	switch {
	case errors.Is(err, smartconnect.ErrOutcomeUnknown), ok:
		return metrics.IPUnclear, msg // no answer of the broker, or no verdict
	case reIPWord.MatchString(msg):
		return metrics.IPRefused, msg
	case reNoOrder.MatchString(msg):
		return metrics.IPAccepted, msg
	}
	return metrics.IPUnclear, msg
}

// ipCheckClient is the logged-in Angel client: the order session, else the
// read-only one of paper mode. nil without a login; it never logs in or
// arms real orders.
func (svc *Service) ipCheckClient() orderCanceller {
	sm := svc.candleSession()
	if sm == nil {
		return nil
	}
	if c := sm.GetClient(); c != nil {
		return c
	}
	return nil
}

// checkAngelIP runs one test and keeps its result for the dashboard. It
// does nothing when one started in the last 10 s.
func (svc *Service) checkAngelIP(ctx context.Context, c orderCanceller, now time.Time) {
	w := &svc.serverIP
	w.mu.Lock()
	if !w.testedAt.IsZero() && now.Sub(w.testedAt) < ipCheckEvery {
		w.mu.Unlock()
		return
	}
	w.testedAt = now
	ip := w.cur.IP
	w.mu.Unlock()

	result, msg := metrics.IPUnclear, "no Angel login on the server"
	var ms float64
	if c != nil {
		c.WarmOnce()
		sent := time.Now()
		res, err := c.CancelOrder(ipCheckOrderID, "NORMAL")
		if !errors.Is(err, smartconnect.ErrOutcomeUnknown) {
			ms = float64(time.Since(sent).Microseconds()) / 1000
		}
		result, msg = readIPAnswer(res, err)
	}
	w.mu.Lock()
	w.cur.Test = &metrics.ServerIPTest{Result: result, Message: msg, IP: ip, At: now.UTC().Format(time.RFC3339Nano), MS: ms}
	w.mu.Unlock()
	log.Printf("[stratengine] Angel IP test (no order): %s in %.0f ms — %q", result, ms, msg)
	svc.saveServerIP(ctx)
}

// ipCheckLoop runs the tests the dashboard asks for, resubscribing if the
// subscription drops.
func (svc *Service) ipCheckLoop(ctx context.Context) {
	if svc.redisWriter == nil {
		return
	}
	for ctx.Err() == nil {
		sub := svc.redisWriter.Client().Subscribe(ctx, model.IPCheckChannel)
		ch := sub.Channel()
	recv:
		for {
			select {
			case <-ctx.Done():
				break recv
			case _, ok := <-ch:
				if !ok {
					break recv
				}
				svc.checkAngelIP(ctx, svc.ipCheckClient(), time.Now())
			}
		}
		_ = sub.Close()
		sleepCtx(ctx, time.Second)
	}
}
