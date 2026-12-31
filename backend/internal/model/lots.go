package model

import (
	"fmt"
	"strings"
)

// MaxLotsPerTrade bounds the dashboard's lots per trade when the exchange
// limit of an index is not known; the limit itself (LotSetting.MaxLots) is
// usually lower.
const MaxLotsPerTrade = 50

// LotSetting is one index's trade size as the engine applies it.
type LotSetting struct {
	Index   string `json:"index"`              // NIFTY, SENSEX, …
	Lots    int64  `json:"lots"`               // per trade, paper and real
	LotSize int64  `json:"lot_size,omitempty"` // of the nearest expiry, from the instrument master; 0 = unknown
	Expiry  string `json:"expiry,omitempty"`   // that expiry, YYYY-MM-DD
	MaxLots int64  `json:"max_lots,omitempty"` // exchange limit of one order, in lots; 0 = unknown
}

// CheckLots validates lots per trade by index. limits is what the engine
// last reported; an index missing there has only the general bound.
func CheckLots(lots map[string]int64, known func(index string) bool, limits []LotSetting) error {
	for index, n := range lots {
		if index != strings.ToUpper(index) || !known(index) {
			return fmt.Errorf("unknown index %q", index)
		}
		most := int64(MaxLotsPerTrade)
		for _, l := range limits {
			if l.Index == index && l.MaxLots > 0 {
				most = min(most, l.MaxLots)
			}
		}
		if n < 1 || n > most {
			return fmt.Errorf("%s lots must be between 1 and %d", index, most)
		}
	}
	return nil
}
