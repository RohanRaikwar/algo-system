package metrics

import "testing"

func TestSummarizePlaceAcks(t *testing.T) {
	recent := []PlaceAckSample{ // newest first
		{MS: 900, OK: false},
		{MS: 80, OK: true},
		{MS: 120, OK: true},
		{MS: 100, OK: true},
	}
	s := SummarizePlaceAcks(recent)
	if s.Count != 3 || s.LastMS != 80 || s.AvgMS != 100 || s.MaxMS != 120 || s.P95MS != 120 {
		t.Fatalf("%+v", s)
	}
	if e := SummarizePlaceAcks(nil); e.Count != 0 || e.AvgMS != 0 {
		t.Fatalf("empty %+v", e)
	}
}
