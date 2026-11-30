package clockcheck

import (
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// fakeNTP answers every request with a clock that runs skew ahead of ours.
func fakeNTP(t *testing.T, skew time.Duration, mode byte, stratum byte) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 48)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n < 48 {
				continue
			}
			recv := time.Now().Add(skew)
			resp := make([]byte, 48)
			resp[0] = 0x20 | mode // version 4
			resp[1] = stratum
			copy(resp[24:32], buf[40:48]) // originate = client's transmit
			binary.BigEndian.PutUint64(resp[32:], toNTP(recv))
			binary.BigEndian.PutUint64(resp[40:], toNTP(time.Now().Add(skew)))
			_, _ = pc.WriteTo(resp, addr)
		}
	}()
	return pc.LocalAddr().String()
}

func TestQueryMeasuresOffset(t *testing.T) {
	for _, skew := range []time.Duration{500 * time.Millisecond, -1200 * time.Millisecond, 0} {
		addr := fakeNTP(t, skew, 4, 2)
		r, err := Query(context.Background(), addr)
		if err != nil {
			t.Fatal(err)
		}
		if d := r.Offset - skew; d > 20*time.Millisecond || d < -20*time.Millisecond {
			t.Fatalf("skew %v: offset %v", skew, r.Offset)
		}
		if r.RTT < 0 || r.RTT > time.Second {
			t.Fatalf("rtt %v", r.RTT)
		}
	}
}

func TestQueryRejectsBadReplies(t *testing.T) {
	if _, err := Query(context.Background(), fakeNTP(t, 0, 3, 2)); err == nil {
		t.Fatal("mode 3 reply accepted")
	}
	if _, err := Query(context.Background(), fakeNTP(t, 0, 4, 0)); err == nil {
		t.Fatal("kiss-of-death accepted")
	}
}

func TestNTPTimeRoundTrip(t *testing.T) {
	now := time.Date(2026, 11, 30, 4, 15, 7, 123456789, time.UTC)
	if d := fromNTP(toNTP(now)).Sub(now); d > time.Microsecond || d < -time.Microsecond {
		t.Fatalf("round trip off by %v", d)
	}
}

func TestBestMeasuresOffset(t *testing.T) {
	addr := fakeNTP(t, 800*time.Millisecond, 4, 2)
	r, err := Best(context.Background(), addr, 3)
	if err != nil {
		t.Fatal(err)
	}
	if d := r.Offset - 800*time.Millisecond; d > 20*time.Millisecond || d < -20*time.Millisecond {
		t.Fatalf("offset %v", r.Offset)
	}
	if _, err := Best(context.Background(), fakeNTP(t, 0, 3, 2), 3); err == nil {
		t.Fatal("all bad replies accepted")
	}
}

func TestOffsetStored(t *testing.T) {
	t.Cleanup(func() { SetOffset(0) })
	SetOffset(-250 * time.Millisecond)
	if Offset() != -250*time.Millisecond {
		t.Fatalf("offset %v", Offset())
	}
}
