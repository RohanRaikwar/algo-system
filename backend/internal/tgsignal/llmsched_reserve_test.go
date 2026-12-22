package tgsignal

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// Slow noise and audit reads never take every worker: an exit read starts
// while they still run.
func TestSchedulerExitNotBehindNoise(t *testing.T) {
	gate := make(chan struct{})
	r := &scriptReader{res: func(text, ctx string) (LLMResult, error) {
		if text != "exit" {
			<-gate
		}
		return agreeing(text, ctx)
	}}
	s := newLLMScheduler(llmLimits{Workers: 4})
	s.addProvider("p", r, llmLimits{})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		p := prioNoise
		if i%2 == 0 {
			p = prioAudit
		}
		s.submit(&llmJob{prio: p, text: fmt.Sprint("chat ", i), deadline: time.Now().Add(time.Minute), done: func(LLMResult, error) { wg.Done() }})
	}
	waitFor(t, "noise running", func() bool { return r.n() >= 2 })
	exit := make(chan struct{})
	s.submit(&llmJob{prio: prioExit, text: "exit", deadline: time.Now().Add(time.Minute), done: func(LLMResult, error) { close(exit) }})
	select {
	case <-exit:
	case <-time.After(time.Second):
		t.Error("the exit read waited for noise reads")
	}
	close(gate)
	wg.Wait() // every noise read still runs in the end
}

// Noise leaves lowReservePct of a key's minute tokens for trade reads.
func TestSchedulerNoiseLeavesMinuteTokens(t *testing.T) {
	r := &scriptReader{res: agreeing}
	s := newLLMScheduler(llmLimits{Workers: 4})
	s.cost = func(string, string) int { return 1000 }
	s.addProvider("p", r, llmLimits{TPM: 8000})
	for i := range 8 {
		s.submit(&llmJob{prio: prioNoise, text: fmt.Sprint("chat ", i), deadline: time.Now().Add(time.Minute), done: func(LLMResult, error) {}})
	}
	waitFor(t, "noise read", func() bool { return r.n() >= 5 })
	time.Sleep(50 * time.Millisecond)
	if n := r.n(); n != 5 { // 8000 − 5×1000 = 3000; one more would leave under 2400
		t.Fatalf("%d noise reads, want 5", n)
	}
	exit := make(chan struct{})
	s.submit(&llmJob{prio: prioExit, text: "exit", deadline: time.Now().Add(time.Minute), done: func(LLMResult, error) { close(exit) }})
	select {
	case <-exit:
	case <-time.After(time.Second):
		t.Fatal("no tokens left for the exit read")
	}
}
