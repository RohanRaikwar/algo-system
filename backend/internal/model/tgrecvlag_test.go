package model

import (
	"testing"
	"time"
)

func TestTGRecvLagMS(t *testing.T) {
	sent := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC) // whole second, as Telegram sends
	recv := sent.Add(1400 * time.Millisecond)             // host clock
	cases := []struct {
		offset time.Duration
		want   int64
	}{
		{0, 1400},
		{-600 * time.Millisecond, 800}, // host clock 600 ms fast
		{300 * time.Millisecond, 1700}, // host clock 300 ms slow
		{-2 * time.Second, 1},          // never 0 or negative
	}
	for _, c := range cases {
		if got := TGRecvLagMS(sent, recv, c.offset); got != c.want {
			t.Fatalf("offset %v: %d, want %d", c.offset, got, c.want)
		}
	}
	if TGRecvLagMS(time.Time{}, recv, 0) != 0 || TGRecvLagMS(sent, time.Time{}, 0) != 0 {
		t.Fatal("missing stamp measured")
	}
}

func TestTGRecvLagRange(t *testing.T) {
	if lo, hi := TGRecvLagRange(1400); lo != 400 || hi != 1400 {
		t.Fatalf("%d–%d", lo, hi)
	}
	if lo, hi := TGRecvLagRange(700); lo != 0 || hi != 700 {
		t.Fatalf("%d–%d", lo, hi)
	}
}
