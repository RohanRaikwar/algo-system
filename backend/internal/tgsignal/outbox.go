package tgsignal

import (
	"context"
	"log"
	"sync"
	"time"

	"trading-systemv1/internal/model"
)

// The outbox keeps calls and follow-ups Redis did not take and sends them
// again, oldest first, until they are delivered or too old to act on. An
// exit must not be lost because Redis was away for a few seconds. While
// anything waits, new messages queue behind it, so a call and its
// follow-ups keep their order. It is in memory: a tgsignal restart before
// Redis is back loses what waits.

// outboxMaxAge is how long a call or an ordinary follow-up is worth
// sending: stratengine refuses older ones (tgSignalMaxAge). Follow-ups that
// end a call, and next-day calls, are kept for their IST day.
const outboxMaxAge = 2 * time.Minute

// outItem is one message for stratengine.
type outItem struct {
	channel, stream string
	payload         []byte
	expires         time.Time
	chat            int64
	msgID           int
	what            string // "call", "exit", … for logs and notes
	// closes: it ends a call or trade; the operator is told when it is
	// delayed or lost.
	closes bool
}

type outbox struct {
	// send delivers one item. retry is true when an earlier attempt failed,
	// so the item may have arrived all the same.
	send func(ctx context.Context, it outItem, retry bool) error
	// note reports an item queued, delivered late or given up. It must not
	// block.
	note  func(it outItem, line string, alert bool)
	every time.Duration

	mu    sync.Mutex
	items []outItem
	wake  chan struct{}
}

func newOutbox(send func(context.Context, outItem, bool) error, note func(outItem, string, bool)) *outbox {
	return &outbox{send: send, note: note, every: time.Second, wake: make(chan struct{}, 1)}
}

func (o *outbox) waiting() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.items) > 0
}

// publish sends it now, or queues it when Redis does not take it or
// earlier items still wait.
func (o *outbox) publish(ctx context.Context, it outItem) {
	why := "earlier messages still wait for Redis"
	if !o.waiting() {
		err := o.send(ctx, it, false)
		if err == nil {
			return
		}
		why = err.Error()
	}
	o.mu.Lock()
	o.items = append(o.items, it)
	o.mu.Unlock()
	select {
	case o.wake <- struct{}{}:
	default:
	}
	o.note(it, "PUBLISH_QUEUED: "+it.what+" not sent yet, retrying: "+why, it.closes)
}

// run sends queued items until ctx ends.
func (o *outbox) run(ctx context.Context) {
	for ctx.Err() == nil {
		if !o.waiting() {
			select {
			case <-ctx.Done():
				return
			case <-o.wake:
			}
			continue
		}
		if !o.step(ctx, time.Now()) && !sleepCtx(ctx, o.every) {
			return
		}
	}
}

// step handles the oldest item: false when it must be tried again. Only
// run calls it, so the head does not change meanwhile.
func (o *outbox) step(ctx context.Context, now time.Time) bool {
	o.mu.Lock()
	if len(o.items) == 0 {
		o.mu.Unlock()
		return true
	}
	it := o.items[0]
	o.mu.Unlock()
	line, alert := "PUBLISH_LATE: "+it.what+" sent after a retry", false
	if now.After(it.expires) {
		line, alert = "PUBLISH_LOST: "+it.what+" never sent, now too old to act on", true
	} else if err := o.send(ctx, it, true); err != nil {
		return false
	}
	o.mu.Lock()
	o.items = o.items[1:]
	o.mu.Unlock()
	o.note(it, line, alert)
	return true
}

// expiresAt is when a message received at recv is no longer worth sending.
func expiresAt(recv time.Time, allDay bool) time.Time {
	if recv.IsZero() {
		recv = time.Now()
	}
	if !allDay {
		return recv.Add(outboxMaxAge)
	}
	y, m, d := recv.In(istZone).Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, istZone)
}

// noteOutbox logs an outbox event, puts it on the message's timeline and
// tells the operator when asked. The writes run on their own goroutine:
// Redis may be the thing that is down.
func (svc *Service) noteOutbox(it outItem, line string, alert bool) {
	log.Printf("[tgsignal] 📮 %s %s", model.TGMsgKey(it.chat, it.msgID), line)
	go func() {
		if alert && svc.h.alert != nil {
			svc.h.alert(model.TGMsgKey(it.chat, it.msgID) + " " + line)
		}
		svc.h.noteOutcome(it.chat, it.msgID, line)
	}()
}
