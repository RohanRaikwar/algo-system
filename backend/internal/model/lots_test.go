package model

import "testing"

func TestCheckLots(t *testing.T) {
	known := func(i string) bool { return i == "NIFTY" || i == "SENSEX" }
	limits := []LotSetting{{Index: "NIFTY", LotSize: 65, MaxLots: 27}, {Index: "SENSEX"}}
	for _, c := range []struct {
		lots map[string]int64
		ok   bool
	}{
		{nil, true},
		{map[string]int64{"NIFTY": 1, "SENSEX": 2}, true},
		{map[string]int64{"NIFTY": 27}, true},
		{map[string]int64{"NIFTY": 28}, false}, // above the exchange limit
		{map[string]int64{"NIFTY": 0}, false},
		{map[string]int64{"SENSEX": -1}, false},
		{map[string]int64{"SENSEX": 50}, true}, // limit unknown: the general bound
		{map[string]int64{"SENSEX": 51}, false},
		{map[string]int64{"GOLD": 1}, false},
		{map[string]int64{"nifty": 1}, false},
	} {
		if err := CheckLots(c.lots, known, limits); (err == nil) != c.ok {
			t.Errorf("%v: %v, want ok=%v", c.lots, err, c.ok)
		}
	}
}
