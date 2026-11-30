package main

import "testing"

func TestTestPrice(t *testing.T) {
	cases := []struct {
		ltp, below, want int64
		ok               bool
	}{
		{14000, 20, 11200, true}, // ₹140 → ₹112
		{14033, 20, 11225, true}, // rounded down to ₹0.05
		{14000, 10, 0, false},    // 90% of LTP: could fill
		{14000, 15, 0, false},    // exactly 85%
		{0, 20, 0, false},        // no LTP
		{10, 90, 0, false},       // rounds to 0
	}
	for _, c := range cases {
		got, err := testPrice(c.ltp, c.below)
		if (err == nil) != c.ok || got != c.want {
			t.Fatalf("ltp %d below %d: %d, %v", c.ltp, c.below, got, err)
		}
	}
}

func TestFillLimits(t *testing.T) {
	if got := buyLimit(14033, 200); got != 14235 {
		t.Fatalf("buy %d", got)
	}
	if got := buyLimit(14000, 200); got != 14200 {
		t.Fatalf("buy %d", got)
	}
	if got := sellLimit(14033, 200); got != 13830 {
		t.Fatalf("sell %d", got)
	}
	if got := sellLimit(100, 200); got != tickPaise {
		t.Fatalf("sell floor %d", got)
	}
}
