package tgsignal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// llmRemote sends reads to the llmreader service. tgsignal's own queue
// stays ready: it takes every read while the service is down, and the reads
// it lost, so the service can stop or restart without losing one.
type llmRemote struct {
	rdb  *redis.Client
	main *llmScheduler // own queue, the fallback
	self string        // id prefix of this process

	mu      sync.Mutex
	seq     int
	pending map[string]*remoteJob
	frameAt time.Time // last sign of life
	stats   llmQueueStats
	wasUp   bool
}

type remoteJob struct {
	j      *llmJob
	missed int // frames in a row that did not list it
}

func newLLMRemote(rdb *redis.Client, main *llmScheduler) *llmRemote {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return &llmRemote{rdb: rdb, main: main, self: hex.EncodeToString(b[:]), pending: make(map[string]*remoteJob)}
}

// up reports a service that gave a sign of life lately.
func (c *llmRemote) up() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.upLocked()
}

func (c *llmRemote) upLocked() bool {
	return !c.frameAt.IsZero() && time.Since(c.frameAt) < llmFrameLost
}

// providers is how many companies the service can ask, 0 while it is down.
func (c *llmRemote) providers() int {
	st, ok := c.queueStats()
	if !ok {
		return 0
	}
	return st.Providers
}

// queueStats is the service's queue, ok false while it is down.
func (c *llmRemote) queueStats() (llmQueueStats, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stats, c.upLocked()
}

// submit sends j to the service, or to tgsignal's own queue when the
// service is down. It does not block.
func (c *llmRemote) submit(j *llmJob) {
	c.mu.Lock()
	if !c.upLocked() || c.stats.Providers == 0 { // no company there: ours may have one
		c.mu.Unlock()
		c.local(&remoteJob{j: j})
		return
	}
	c.seq++
	id := fmt.Sprintf("%s-%d", c.self, c.seq)
	c.pending[id] = &remoteJob{j: j}
	c.mu.Unlock()
	go func() {
		b, err := json.Marshal(llmRequest{ID: id, Prio: j.prio, Text: j.text, Ctx: j.ctxText, Deadline: j.deadline})
		var heard int64
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			heard, err = c.rdb.Publish(ctx, model.LLMReadChannel, b).Result()
		}
		if err != nil || heard == 0 { // Redis away, or nobody listens
			if p := c.take(id); p != nil {
				c.local(p)
			}
		}
	}()
}

// take removes a read from the pending ones; nil if it was settled. Whoever
// takes it settles it, so each read is answered once.
func (c *llmRemote) take(id string) *remoteJob {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pending[id]
	delete(c.pending, id)
	return p
}

// local reads p on tgsignal's own queue.
func (c *llmRemote) local(p *remoteJob) {
	c.main.submit(p.j)
}

// run receives replies and signs of life until ctx ends.
func (c *llmRemote) run(ctx context.Context) {
	sub := c.rdb.Subscribe(ctx, model.LLMReplyChannel, model.LLMStatusChannel)
	defer sub.Close()
	ch := sub.Channel(redis.WithChannelSize(1000))
	t := time.NewTicker(llmFrameEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.check()
		case m, ok := <-ch:
			if !ok {
				return
			}
			c.receive(m.Channel, []byte(m.Payload))
		}
	}
}

func (c *llmRemote) receive(channel string, b []byte) {
	if channel == model.LLMStatusChannel {
		var f llmFrame
		if err := json.Unmarshal(b, &f); err == nil {
			c.frame(f)
		}
		return
	}
	var rep llmReply
	if err := json.Unmarshal(b, &rep); err != nil {
		log.Printf("[tgsignal] llmreader reply: %v", err)
		return
	}
	if p := c.take(rep.ID); p != nil {
		p.j.done(rep.result())
	}
}

// frame notes a sign of life. A read two frames in a row do not list is
// lost (the service restarted, or its reply did not arrive): read it here.
func (c *llmRemote) frame(f llmFrame) {
	var lost []*remoteJob
	c.mu.Lock()
	c.frameAt, c.stats = time.Now(), f.Stats
	for id, p := range c.pending {
		if slices.Contains(f.Open, id) {
			p.missed = 0
		} else if p.missed++; p.missed >= 2 {
			lost = append(lost, p)
			delete(c.pending, id)
		}
	}
	c.mu.Unlock()
	c.takeOver(lost, "not known to llmreader")
}

// check takes back every read when the service is down.
func (c *llmRemote) check() {
	c.mu.Lock()
	up := c.upLocked()
	if up != c.wasUp {
		c.wasUp = up
		if up {
			log.Printf("[tgsignal] 🧠 llmreader is up: it reads for us")
		} else {
			log.Printf("[tgsignal] ⚠️ llmreader does not answer: tgsignal reads by itself")
		}
	}
	var lost []*remoteJob
	if !up {
		for id, p := range c.pending {
			lost = append(lost, p)
			delete(c.pending, id)
		}
	}
	c.mu.Unlock()
	c.takeOver(lost, "llmreader is down")
}

func (c *llmRemote) takeOver(jobs []*remoteJob, why string) {
	for _, p := range jobs {
		log.Printf("[tgsignal] ⚠️ %s read taken back: %s", p.j.prio, why)
		c.local(p)
	}
}
