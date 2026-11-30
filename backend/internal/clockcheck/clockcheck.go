// Package clockcheck measures the host clock's offset from an NTP server.
//
// The latency figures shown for Telegram calls compare our clock with
// someone else's: "recv" uses Telegram's send time, "feed lag" uses Angel
// One's exchange timestamp. A host clock that is 500 ms off adds 500 ms to
// (or hides it from) those numbers. Logging the offset tells which part of
// a lag is real delay and which part is clock skew. Offset gives the last
// measured offset so a process can take the skew out of those figures.
package clockcheck

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"trading-systemv1/config"
)

const (
	defaultServer = "time.google.com"
	// every is how often the offset is measured; logEvery how often it is
	// logged when it has not moved by more than logMove.
	every    = 10 * time.Minute
	logEvery = time.Hour
	logMove  = 20 * time.Millisecond
	// samples is how many NTP queries one measurement makes; the one with
	// the shortest round trip wins (its offset has the smallest error).
	samples = 4
	// WarnAbove is the offset at which the log line becomes a warning.
	WarnAbove = 100 * time.Millisecond
	// ntpEpochOffset is the seconds from 1900-01-01 (NTP) to 1970-01-01.
	ntpEpochOffset = 2208988800
)

// Result is one measurement. Offset is server time minus local time: a
// positive offset means the host clock is behind.
type Result struct {
	Server string
	Offset time.Duration
	RTT    time.Duration
}

func (r Result) String() string {
	return fmt.Sprintf("clock offset %+.1fms vs %s (rtt %.1fms)",
		float64(r.Offset.Microseconds())/1000, r.Server, float64(r.RTT.Microseconds())/1000)
}

// Query asks one NTP server (host or host:port) for the time (SNTP, RFC 4330).
func Query(ctx context.Context, server string) (Result, error) {
	if !strings.Contains(server, ":") {
		server += ":123"
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp", server)
	if err != nil {
		return Result{}, err
	}
	defer conn.Close()
	deadline := time.Now().Add(3 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return Result{}, err
	}

	req := make([]byte, 48)
	req[0] = 0x23 // LI 0, version 4, mode 3 (client)
	t0 := time.Now()
	sent := toNTP(t0)
	binary.BigEndian.PutUint64(req[40:], sent)
	if _, err := conn.Write(req); err != nil {
		return Result{}, err
	}
	resp := make([]byte, 48)
	n, err := conn.Read(resp)
	t3 := time.Now()
	if err != nil {
		return Result{}, err
	}
	if n < 48 {
		return Result{}, fmt.Errorf("short NTP reply (%d bytes)", n)
	}
	if mode := resp[0] & 0x7; mode != 4 {
		return Result{}, fmt.Errorf("NTP reply mode %d, want 4", mode)
	}
	if resp[1] == 0 {
		return Result{}, fmt.Errorf("NTP kiss-of-death %q", resp[12:16])
	}
	if binary.BigEndian.Uint64(resp[24:]) != sent {
		return Result{}, fmt.Errorf("NTP reply does not answer our request")
	}
	t1 := fromNTP(binary.BigEndian.Uint64(resp[32:]))
	t2 := fromNTP(binary.BigEndian.Uint64(resp[40:]))
	// t0/t3 keep the monotonic reading, so t3.Sub(t0) is exact; Round(0)
	// strips it where we compare with the server's wall time.
	w0, w3 := t0.Round(0), t3.Round(0)
	return Result{
		Server: server,
		Offset: (t1.Sub(w0) + t2.Sub(w3)) / 2,
		RTT:    t3.Sub(t0) - t2.Sub(t1),
	}, nil
}

func toNTP(t time.Time) uint64 {
	ns := t.UnixNano()
	sec := uint64(ns/1e9) + ntpEpochOffset
	frac := uint64(ns%1e9) << 32 / 1e9
	return sec<<32 | frac
}

func fromNTP(v uint64) time.Time {
	sec := int64(v>>32) - ntpEpochOffset
	ns := int64((v & 0xffffffff) * 1e9 >> 32)
	return time.Unix(sec, ns)
}

// Loop logs the offset at start and every hour until ctx ends. Server is
// offsetNS is the last measured offset (true time − host clock), 0 before
// the first measurement or with the check off.
var offsetNS atomic.Int64

// Offset is the last measured offset of the host clock: true time is
// time.Now().Add(Offset()). 0 until a measurement succeeds.
func Offset() time.Duration { return time.Duration(offsetNS.Load()) }

// SetOffset sets the offset Offset returns (tests).
func SetOffset(d time.Duration) { offsetNS.Store(int64(d)) }

// Best queries server n times and returns the reply with the shortest
// round trip. It fails only when every query fails.
func Best(ctx context.Context, server string, n int) (Result, error) {
	var best Result
	var firstErr error
	ok := false
	for range n {
		r, err := Query(ctx, server)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !ok || r.RTT < best.RTT {
			best, ok = r, true
		}
	}
	if !ok {
		return Result{}, firstErr
	}
	return best, nil
}

// CLOCK_CHECK_NTP (default time.google.com); "off" disables it. name is
// the log prefix ("mdengine", "tgsignal"). Each measurement is stored for
// Offset.
func Loop(ctx context.Context, name string) {
	server := strings.TrimSpace(config.GetEnv("CLOCK_CHECK_NTP", defaultServer))
	if server == "" || strings.EqualFold(server, "off") {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	var logged time.Time
	var loggedOffset time.Duration
	for {
		qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		r, err := Best(qctx, server, samples)
		cancel()
		if err == nil {
			SetOffset(r.Offset)
		}
		moved := r.Offset - loggedOffset
		switch {
		case err != nil && ctx.Err() == nil:
			log.Printf("[%s] ⚠️  clock check %s: %v", name, server, err)
		case err != nil:
		case time.Since(logged) < logEvery && moved < logMove && moved > -logMove:
			// unchanged: logged at most hourly
		case r.Offset > WarnAbove || r.Offset < -WarnAbove:
			log.Printf("[%s] ⚠️  %s — corrected in Telegram recv figures", name, r)
			logged, loggedOffset = time.Now(), r.Offset
		default:
			log.Printf("[%s] 🕒 %s", name, r)
			logged, loggedOffset = time.Now(), r.Offset
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
