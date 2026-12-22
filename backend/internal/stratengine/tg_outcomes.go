package stratengine

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// Outcomes (what became of each call) go to tgsignal on
// model.TGOutcomeStream, written by one goroutine in the order they
// happened and tried again while Redis is away. They are also published on
// model.TGOutcomeChannel for the phone notifications.

const (
	tgOutcomeMaxLen  = 5000 // entries kept in the stream
	tgOutcomeBacklog = 5000 // outcomes waiting while Redis is away
)

var tgOutcomeRetry = time.Second

// outcomeQueue holds the outcomes not yet in Redis, oldest first.
type outcomeQueue struct {
	mu      sync.Mutex
	q       [][]byte
	sending bool
}

// add queues b and reports whether the caller must start the sender.
func (o *outcomeQueue) add(b []byte) (start bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.q) >= tgOutcomeBacklog {
		log.Printf("[stratengine] ⚠️  %d outcomes waiting for Redis: oldest dropped", len(o.q))
		o.q = o.q[1:]
	}
	o.q = append(o.q, b)
	start = !o.sending
	o.sending = true
	return start
}

func (o *outcomeQueue) idle() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.sending
}

// next takes the oldest outcome; without one the sender ends.
func (o *outcomeQueue) next() ([]byte, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.q) == 0 {
		o.sending = false
		return nil, false
	}
	b := o.q[0]
	o.q = o.q[1:]
	return b, true
}

// queueTGOutcome stamps an outcome and queues it. It never blocks, so
// strategies may call it under their lock.
func (svc *Service) queueTGOutcome(at time.Time, callKey, event, detail string) {
	svc.tgStates.apply(callKey, event, at)
	if svc.redisWriter == nil {
		return
	}
	o := svc.tgOutcome(callKey, event, detail, at)
	if o.MS > 0 && (event == "ENTERED" || event == "FILLED") {
		log.Printf("[stratengine] ⏱ telegram call %s %s %dms after the message was received", callKey, event, o.MS)
	}
	b, err := json.Marshal(o)
	if err != nil {
		return
	}
	if svc.tgOutcomes.add(b) {
		go svc.sendTGOutcomes(svc.redisWriter.Client())
	}
}

func (svc *Service) sendTGOutcomes(client *goredis.Client) {
	for {
		b, ok := svc.tgOutcomes.next()
		if !ok {
			return
		}
		for failed := false; ; {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			pipe := client.Pipeline()
			add := pipe.XAdd(ctx, &goredis.XAddArgs{Stream: model.TGOutcomeStream, MaxLen: tgOutcomeMaxLen, Approx: true, Values: map[string]any{"p": b}})
			pipe.Publish(ctx, model.TGOutcomeChannel, b)
			_, _ = pipe.Exec(ctx)
			cancel()
			err := add.Err()
			if err == nil {
				break
			}
			if errors.Is(err, goredis.ErrClosed) {
				return // shutting down
			}
			if !failed {
				failed = true
				log.Printf("[stratengine] ⚠️  tg outcome not sent, trying again until Redis is back: %v", err)
			}
			time.Sleep(tgOutcomeRetry)
		}
	}
}

// flushTGOutcomes waits up to d for the queued outcomes to be sent.
func (svc *Service) flushTGOutcomes(d time.Duration) {
	for end := time.Now().Add(d); !svc.tgOutcomes.idle(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			log.Printf("[stratengine] ⚠️  shutdown: some call outcomes were not sent")
			return
		}
	}
}

// Kinds of an EXIT outcome (model.TGOutcome.ExitKind).
const (
	exitKindTarget = "target"
	exitKindStop   = "stop"
	exitKindCaller = "caller"
	exitKindEOD    = "eod"
	exitKindManual = "manual"
	exitKindOther  = "other"
)

// exitKindOf is the kind of an exit reason (strategy.TelegramSignal's
// reasons, the EOD flatten and the dashboard's exit): the one place that
// reads that text.
func exitKindOf(reason string) string {
	for _, k := range []struct{ prefix, kind string }{
		{"TG TARGET", exitKindTarget},
		{"TG SL", exitKindStop},
		{"TG RAISED STOP", exitKindStop},
		{"TG MANUAL STOP", exitKindStop},
		{"TG CALLER", exitKindCaller},
		{"EOD", exitKindEOD},
		{"MANUAL EXIT", exitKindManual},
	} {
		if strings.HasPrefix(reason, k.prefix) {
			return k.kind
		}
	}
	return exitKindOther
}
