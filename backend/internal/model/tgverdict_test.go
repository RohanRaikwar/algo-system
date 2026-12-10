package model

import "testing"

// An exit not acted on because it fits several open calls stays in the
// group's trade history, so the dashboard keeps showing it.
func TestTGTradeVerdictAmbiguousExit(t *testing.T) {
	if !TGTradeVerdict("AMBIGUOUS_EXIT") {
		t.Fatal("AMBIGUOUS_EXIT is a trade message")
	}
}
