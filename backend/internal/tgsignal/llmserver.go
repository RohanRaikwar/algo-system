package tgsignal

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/go-redis/redis/v8"

	"trading-systemv1/internal/heartbeat"
	"trading-systemv1/internal/model"
)

// LLMServer is the llmreader service: it owns the LLM queue, the provider
// keys' budgets and rate limits, and answers tgsignal's reads over Redis.
type LLMServer struct {
	rdb  *redis.Client
	main *llmScheduler
	// companies keeps main's companies current; nil in tests.
	companies *llmCompanies

	mu   sync.Mutex
	open map[string]bool // read, not answered yet
}

// NewLLMServer builds the service. Its companies come from the dashboard, and
// it waits without one.
func NewLLMServer(cfg Config) *LLMServer {
	q := newMainQueue(cfg)
	q.onNoQuota = noQuotaAlert(operatorAlert())
	rdb := redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword})
	s := newLLMServer(rdb, q)
	s.companies = newLLMCompanies(cfg, rdb, q)
	return s
}

func newLLMServer(rdb *redis.Client, main *llmScheduler) *LLMServer {
	return &LLMServer{rdb: rdb, main: main, open: make(map[string]bool)}
}

// Run answers reads until ctx ends. Reads still open then are taken back by
// tgsignal.
func (s *LLMServer) Run(ctx context.Context) error {
	sub := s.rdb.Subscribe(ctx, model.LLMReadChannel)
	defer sub.Close()
	if _, err := sub.Receive(ctx); err != nil { // subscribed before the first frame
		return fmt.Errorf("subscribe %s: %w", model.LLMReadChannel, err)
	}
	ch := sub.Channel(redis.WithChannelSize(1000))
	go heartbeat.NewPublisher(heartbeat.LLMReader, s.rdb).Run(ctx)
	go s.frames(ctx)
	if s.companies != nil {
		go s.companies.run(ctx)
	}
	log.Printf("[llmreader] ready")
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case m, ok := <-ch:
			if !ok {
				return fmt.Errorf("subscription to %s closed", model.LLMReadChannel)
			}
			var req llmRequest
			if err := json.Unmarshal([]byte(m.Payload), &req); err != nil {
				log.Printf("[llmreader] request: %v", err)
				continue
			}
			s.read(req)
		}
	}
}

func (s *LLMServer) read(req llmRequest) {
	if req.Prio < 0 || req.Prio >= numPrios {
		log.Printf("[llmreader] request %s: priority %d unknown", req.ID, req.Prio)
		return // tgsignal takes it back
	}
	s.mu.Lock()
	s.open[req.ID] = true
	s.mu.Unlock()
	s.main.submit(&llmJob{prio: req.Prio, text: req.Text, ctxText: req.Ctx, deadline: req.Deadline, done: func(res LLMResult, err error) {
		go s.reply(newReply(req.ID, res, err))
	}})
}

func (s *LLMServer) reply(rep llmReply) {
	s.publish(model.LLMReplyChannel, rep)
	s.mu.Lock()
	delete(s.open, rep.ID)
	s.mu.Unlock()
}

// frames publishes a sign of life every llmFrameEvery.
func (s *LLMServer) frames(ctx context.Context) {
	for {
		f := llmFrame{Stats: s.main.stats(), Open: []string{}}
		s.mu.Lock()
		for id := range s.open {
			f.Open = append(f.Open, id)
		}
		s.mu.Unlock()
		s.publish(model.LLMStatusChannel, f)
		if !sleepCtx(ctx, llmFrameEvery) {
			return
		}
	}
}

func (s *LLMServer) publish(channel string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		log.Printf("[llmreader] %s: %v", channel, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.rdb.Publish(ctx, channel, b).Err(); err != nil {
		log.Printf("[llmreader] %s: %v", channel, err)
	}
}
