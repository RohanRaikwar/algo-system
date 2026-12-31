package instruments

import (
	"testing"
	"time"
)

// One index can have two lot sizes: SENSEX goes from 20 to 25 with the
// 7 Jan 2027 expiry.
func TestLotSizeOn(t *testing.T) {
	im := &InstrumentMaster{loaded: true}
	im.setInstrumentsLocked([]Instrument{
		{Token: "1", Symbol: "SENSEX26D3185000CE", Name: "SENSEX", Expiry: "31DEC2026", LotSize: "20", InstrumentType: "OPTIDX", ExchSeg: "BFO", Strike: "8500000.000000"},
		{Token: "2", Symbol: "SENSEX2710785000CE", Name: "SENSEX", Expiry: "07JAN2027", LotSize: "25", InstrumentType: "OPTIDX", ExchSeg: "BFO", Strike: "8500000.000000"},
	})
	for _, c := range []struct {
		exp  time.Time
		want int64
	}{
		{time.Date(2026, 12, 31, 0, 0, 0, 0, istZone), 20},
		{time.Date(2027, 1, 7, 0, 0, 0, 0, istZone), 25},
		{time.Date(2027, 1, 14, 0, 0, 0, 0, istZone), 0},
	} {
		if got := im.LotSizeOn("SENSEX", "BFO", c.exp); got != c.want {
			t.Errorf("%s: %d, want %d", c.exp.Format("2006-01-02"), got, c.want)
		}
	}
}
