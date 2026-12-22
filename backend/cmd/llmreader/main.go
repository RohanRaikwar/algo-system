// llmreader owns the LLM providers: one queue, their keys, budgets and rate
// limits. tgsignal sends it reads over Redis and reads by itself while
// llmreader is down.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"trading-systemv1/internal/tgsignal"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds | log.Lshortfile)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	svc := tgsignal.NewLLMServer(tgsignal.LoadConfig())
	if err := svc.Run(ctx); err != nil && ctx.Err() == nil {
		log.Fatalf("[llmreader] fatal: %v", err)
	}
}
