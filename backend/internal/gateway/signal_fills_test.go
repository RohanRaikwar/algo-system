package gateway

import (
	"path/filepath"
	"testing"
	"time"

	"trading-systemv1/internal/pnlstore"
)

// Dec 3: the strategy journaled two trades; the ledger bought only one.
// The other BUY and its EXIT are marked not filled.
func TestMarkSignalFills(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pnl.db")
	s, err := pnlstore.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, mustLoadIST()).UTC() // mid-session: never before the ledger's first day
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	ts := func(m int) string { return at(m).Format(time.RFC3339Nano) }
	if err := s.AddTrade(pnlstore.Trade{Strategy: "TG_A", Token: "822401", Qty: 20, EntryPrice: 3815, ExitPrice: 3200,
		EntryAt: at(0).Add(200 * time.Millisecond), ExitAt: at(3)}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutEntry(pnlstore.Entry{Strategy: "TG_C", Token: "500", Qty: 1, Price: 100, At: at(30)}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	svc := NewDailyAnalyticsService([]string{filepath.Join(t.TempDir(), "none.db")}, nil)
	svc.LedgerPath = path

	var f [6]*bool
	rows := []fillRow{ // newest first
		{Strategy: "TG_C", Action: "BUY", Side: "CALL", FNOToken: "BFO:500", CreatedAt: ts(30), Filled: &f[0]},
		{Strategy: "TG_B", Action: "EXIT", Side: "PUT", FNOToken: "822883", CreatedAt: ts(20), Filled: &f[1]},
		{Strategy: "TG_B", Action: "BUY", Side: "PUT", FNOToken: "822883", CreatedAt: ts(15), Filled: &f[2]},
		{Strategy: "TG_A", Action: "EXIT", Side: "CALL", FNOToken: "822401", CreatedAt: ts(3), Filled: &f[3]},
		{Strategy: "TG_A", Action: "BUY", Side: "CALL", FNOToken: "822401", CreatedAt: ts(0), Filled: &f[4]},
		{Strategy: "OLD", Action: "BUY", Side: "CALL", FNOToken: "1", CreatedAt: at(-60 * 24 * 3).Format(time.RFC3339Nano), Filled: &f[5]},
	}
	markSignalFills(svc.signalFills(at(-60*24*3)), rows)
	want := []string{"true", "false", "false", "true", "true", "nil"}
	for i, w := range want {
		got := "nil"
		if f[i] != nil {
			got = map[bool]string{true: "true", false: "false"}[*f[i]]
		}
		if got != w {
			t.Errorf("row %d (%s %s): filled %s, want %s", i, rows[i].Strategy, rows[i].Action, got, w)
		}
	}
}
