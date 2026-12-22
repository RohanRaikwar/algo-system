package stratengine

import (
	"context"
	"net"
	"os/exec"
	"sync"
	"testing"
	"time"

	redisstore "trading-systemv1/internal/store/redis"
)

// parkRedis gives svc a throwaway Redis of its own: outcomes are published,
// and pub/sub on a shared server would reach a running tgsignal.
func parkRedis(t *testing.T, svc *Service) (stop func()) {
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
	var once sync.Once
	stop = func() { once.Do(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }) }
	t.Cleanup(stop)
	svc.redisWriter = redisstore.NewUnchecked(redisstore.WriterConfig{Addr: addr})
	for i := 0; svc.redisWriter.Client().Ping(context.Background()).Err() != nil; i++ {
		if i > 200 {
			t.Fatal("redis-server did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return stop
}
