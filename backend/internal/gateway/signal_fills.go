package gateway

import (
	"strings"
	"time"
)

// Signal log fill marks: a journaled BUY is what the strategy sent, not
// what the executor bought. The P&L ledger records every entry fill, so a
// BUY with no ledger fill between it and its EXIT was never bought (the
// executor refused it, or it never filled). The signal log tags those
// rows "not filled" instead of showing a trade that did not happen.

// fillSlack is how far before the BUY's journal time its fill may be
// stamped (the fill and the journal write race).
const fillSlack = 10 * time.Second

// signalFillIndex holds the ledger's entry fill times.
type signalFillIndex struct {
	from  time.Time              // the ledger covers BUYs from here on
	fills map[string][]time.Time // strategy|token → entry fill times
}

// bareToken drops an "EXCH:" prefix.
func bareToken(t string) string {
	if i := strings.LastIndexByte(t, ':'); i >= 0 {
		return t[i+1:]
	}
	return t
}

// signalFills loads the ledger's entry fills since since; nil without a
// ledger (no marks then).
func (svc *DailyAnalyticsService) signalFills(since time.Time) *signalFillIndex {
	l := svc.ledgerStore()
	if l == nil {
		return nil
	}
	first, ok, err := l.FirstExit()
	if err != nil || !ok {
		return nil
	}
	loc := svc.Location
	if loc == nil {
		loc = mustLoadIST()
	}
	f := first.In(loc)
	idx := &signalFillIndex{from: time.Date(f.Year(), f.Month(), f.Day(), 0, 0, 0, 0, loc), fills: map[string][]time.Time{}}
	add := func(strategy, token string, at time.Time) {
		if !at.IsZero() {
			k := strategy + "|" + bareToken(token)
			idx.fills[k] = append(idx.fills[k], at)
		}
	}
	if since.Before(idx.from) {
		since = idx.from
	}
	trades, err := l.Trades(since.Add(-fillSlack), time.Now().Add(24*time.Hour), "")
	if err != nil {
		return nil
	}
	for _, t := range trades {
		add(t.Strategy, t.Token, t.EntryAt)
	}
	entries, err := l.Entries()
	if err != nil {
		return nil
	}
	for _, e := range entries {
		add(e.Strategy, e.Token, e.At)
	}
	return idx
}

// filled reports whether a BUY journaled at at (closed by an EXIT at
// until, zero while open) was bought; nil when the ledger does not cover it.
func (idx *signalFillIndex) filled(strategy, token string, at, until time.Time) *bool {
	if idx == nil || token == "" || at.Before(idx.from) {
		return nil
	}
	if until.IsZero() {
		until = time.Now()
	}
	yes := false
	for _, t := range idx.fills[strategy+"|"+bareToken(token)] {
		if !t.Before(at.Add(-fillSlack)) && !t.After(until.Add(fillSlack)) {
			yes = true
			break
		}
	}
	return &yes
}

// fillRow is what markSignalFills needs of a signal log row.
type fillRow struct {
	Strategy, Action, Side, FNOToken, CreatedAt string
	Filled                                      **bool
}

// markSignalFills sets Filled on each BUY and on the EXIT that closes it.
// rows are newest first.
func markSignalFills(idx *signalFillIndex, rows []fillRow) {
	if idx == nil {
		return
	}
	// Oldest first: pair each BUY with the next EXIT of its strategy and side.
	open := map[string]int{}
	pairs := map[int]int{} // BUY row → EXIT row
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		k := r.Strategy + "|" + r.Side
		switch r.Action {
		case "BUY":
			open[k] = i
		case "EXIT":
			if b, ok := open[k]; ok {
				pairs[b] = i
				delete(open, k)
			}
		}
	}
	for i, r := range rows {
		if r.Action != "BUY" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, r.CreatedAt)
		if err != nil {
			continue
		}
		var until time.Time
		e, closed := pairs[i]
		if closed {
			until, _ = time.Parse(time.RFC3339Nano, rows[e].CreatedAt)
		}
		f := idx.filled(r.Strategy, r.FNOToken, at, until)
		if f == nil {
			continue
		}
		*r.Filled = f
		if closed {
			*rows[e].Filled = f
		}
	}
}
