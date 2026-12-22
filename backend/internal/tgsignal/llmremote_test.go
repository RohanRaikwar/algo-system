package tgsignal

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

func testRedis(t *testing.T) *redis.Client {
	t.Helper()
	bin, err := exec.LookPath("redis-server")
	if err != nil {
		t.Skip("no redis-server")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	_, port, _ := net.SplitHostPort(addr)
	cmd := exec.Command(bin, "--port", port, "--bind", "127.0.0.1", "--save", "", "--appendonly", "no", "--dir", t.TempDir())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { rdb.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	waitFor(t, "redis", func() bool { return rdb.Ping(context.Background()).Err() == nil })
	return rdb
}

func queueOf(r CallReader, name string) *llmScheduler {
	s := newLLMScheduler(llmLimits{Workers: 4})
	s.addProvider(name, r, llmLimits{})
	return s
}

// remotePair starts the service with svcReader and a client whose own queue
// reads with ownReader. stop ends the service.
func remotePair(t *testing.T, svcReader, ownReader CallReader) (c *llmRemote, stop func()) {
	t.Helper()
	rdb := testRedis(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c = newLLMRemote(rdb, queueOf(ownReader, "own"))
	go c.run(ctx)
	sctx, stop := context.WithCancel(ctx)
	go newLLMServer(rdb, queueOf(svcReader, "service")).Run(sctx)
	waitFor(t, "service up", c.up)
	return c, stop
}

type remoteOut struct {
	res LLMResult
	err error
}

func ask(c *llmRemote, prio llmPrio, text string) (chan remoteOut, *atomic.Int32) {
	out, n := make(chan remoteOut, 4), &atomic.Int32{}
	c.submit(&llmJob{prio: prio, text: text, deadline: time.Now().Add(time.Minute), done: func(res LLMResult, err error) {
		n.Add(1)
		out <- remoteOut{res, err}
	}})
	return out, n
}

func answer(t *testing.T, out chan remoteOut, max time.Duration) remoteOut {
	t.Helper()
	select {
	case o := <-out:
		return o
	case <-time.After(max):
		t.Fatalf("no answer within %s", max)
	}
	return remoteOut{}
}

func TestRemoteReads(t *testing.T) {
	svc := &scriptReader{res: func(text, _ string) (LLMResult, error) {
		switch text {
		case "saved":
			return LLMResult{}, ErrLLMDaySaved
		case "bad":
			return LLMResult{}, errors.New("HTTP 401")
		}
		return LLMResult{Kind: "follow_up", Action: "exit", Usage: Usage{Total: 77}}, nil
	}}
	own := &scriptReader{res: agreeing}
	c, _ := remotePair(t, svc, own)
	out, _ := ask(c, prioExit, "exit")
	if o := answer(t, out, 2*time.Second); o.err != nil || o.res.Action != "exit" || o.res.Usage.Total != 77 || o.res.Provider != "service" {
		t.Fatalf("read %+v", o)
	}
	out, _ = ask(c, prioNoise, "saved")
	if o := answer(t, out, 2*time.Second); o.err != ErrLLMDaySaved { // callers compare with ==
		t.Fatalf("saved: %v", o.err)
	}
	out, _ = ask(c, prioVerify, "bad")
	if o := answer(t, out, 2*time.Second); o.err == nil || o.err.Error() != "HTTP 401" {
		t.Fatalf("bad: %v", o.err)
	}
	if own.n() != 0 {
		t.Fatalf("own queue read %d", own.n())
	}
	if st, ok := c.queueStats(); !ok || st.Providers != 1 {
		t.Fatalf("stats %+v %v", st, ok)
	}
}

// Without the service tgsignal reads by itself, at once.
func TestRemoteAbsent(t *testing.T) {
	c := newLLMRemote(testRedis(t), queueOf(&scriptReader{res: agreeing}, "own"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.run(ctx)
	out, _ := ask(c, prioExit, "exit")
	if o := answer(t, out, 300*time.Millisecond); o.err != nil || o.res.Provider != "own" {
		t.Fatalf("%+v", o)
	}
}

// The service dies with a read open: tgsignal takes it back and answers it
// once, and reads by itself from then on.
func TestRemoteDiesMidRead(t *testing.T) {
	gate := make(chan struct{})
	svc := &scriptReader{gate: gate, res: agreeing}
	c, stop := remotePair(t, svc, &scriptReader{res: agreeing})
	out, n := ask(c, prioExit, "exit")
	waitFor(t, "service reading", func() bool { return svc.n() == 1 })
	stop()
	if o := answer(t, out, llmFrameLost+2*time.Second); o.err != nil || o.res.Provider != "own" {
		t.Fatalf("%+v", o)
	}
	close(gate) // a late reply changes nothing
	time.Sleep(200 * time.Millisecond)
	if n.Load() != 1 {
		t.Fatalf("answered %d times", n.Load())
	}
	out, _ = ask(c, prioExit, "exit 2")
	if o := answer(t, out, 300*time.Millisecond); o.res.Provider != "own" {
		t.Fatalf("after: %+v", o)
	}
}

// A read the service does not know (restarted, or its reply was lost) is
// taken back although the service is up; one it lists is left to it.
func TestRemoteLostRead(t *testing.T) {
	rdb := testRedis(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newLLMRemote(rdb, queueOf(&scriptReader{res: agreeing}, "own"))
	sub := rdb.Subscribe(ctx, model.LLMReadChannel) // listens, never answers
	defer sub.Close()
	if _, err := sub.Receive(ctx); err != nil {
		t.Fatal(err)
	}
	c.frame(llmFrame{Stats: llmQueueStats{Providers: 1}})
	out, _ := ask(c, prioExit, "exit")
	id := c.self + "-1"
	for range 3 {
		c.frame(llmFrame{Stats: llmQueueStats{Providers: 1}, Open: []string{id}})
	}
	select {
	case o := <-out:
		t.Fatalf("taken back while the service has it: %+v", o)
	case <-time.After(50 * time.Millisecond):
	}
	c.frame(llmFrame{Stats: llmQueueStats{Providers: 1}})
	c.frame(llmFrame{Stats: llmQueueStats{Providers: 1}})
	if o := answer(t, out, time.Second); o.res.Provider != "own" {
		t.Fatalf("%+v", o)
	}
}
