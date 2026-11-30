package main

import (
	"fmt"
	"log"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"trading-systemv1/pkg/smartconnect"
)

// maxOverPaise caps -over: a fill-mode LIMIT is at most ₹10 from the LTP.
const maxOverPaise = 1000

// buyLimit is LTP + over, rounded up to the tick; sellLimit is LTP − over,
// rounded down (at least one tick).
func buyLimit(ltp, over int64) int64 {
	p := ltp + over
	if r := p % tickPaise; r != 0 {
		p += tickPaise - r
	}
	return p
}

func sellLimit(ltp, over int64) int64 {
	p := ltp - over
	p -= p % tickPaise
	return max(p, tickPaise)
}

type fillOpts struct {
	exch, symbol, token, product string
	qty, over                    int64
}

// fillRound is one buy-and-sell round's times and prices.
type fillRound struct {
	ltp                       int64
	buySendAck, buyAckFill    time.Duration
	buySendFill, sellSendFill time.Duration
	buyAvg, sellAvg, qty      int64
}

// bookFill reads one order's status, filled qty and average price (paise).
func bookFill(sc *smartconnect.SmartConnect, id string) (status string, filled, avg int64, ok bool) {
	res, err := sc.OrderBook()
	if err != nil {
		return "", 0, 0, false
	}
	rows, _ := res["data"].([]any)
	for _, r := range rows {
		m, _ := r.(map[string]any)
		if fmt.Sprint(m["orderid"]) != id {
			continue
		}
		filled, _ = strconv.ParseInt(strings.TrimSpace(fmt.Sprint(m["filledshares"])), 10, 64)
		if f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(m["averageprice"])), 64); err == nil {
			avg = int64(math.Round(f * 100))
		}
		return strings.ToLower(fmt.Sprint(m["orderstatus"])), filled, avg, true
	}
	return "", 0, 0, false
}

// halt stops the tool after something it cannot handle safely.
func halt(format string, a ...any) {
	log.Fatalf("🚨 "+format+" — check the account now: go run ./cmd/tools/listorders", a...)
}

func (o fillOpts) order(side, typ string, price, qty int64) map[string]any {
	p := map[string]any{
		"variety": "NORMAL", "tradingsymbol": o.symbol, "symboltoken": o.token,
		"transactiontype": side, "exchange": o.exch, "ordertype": typ,
		"producttype": o.product, "duration": "DAY",
		"price": "0", "quantity": strconv.FormatInt(qty, 10),
	}
	if typ == "LIMIT" {
		p["price"] = rupees(price)
	}
	return p
}

// endOrder cancels id unless it is already final, then returns its final
// filled qty and average price. It halts when the order does not end.
func endOrder(sc *smartconnect.SmartConnect, pl *pushLog, id string) (int64, int64) {
	st, filled, avg, _ := bookFill(sc, id)
	if st != "complete" && st != "cancelled" && st != "rejected" {
		if _, err := sc.CancelOrder(id, "NORMAL"); err != nil {
			log.Printf("   cancel %s: %v", id, err)
		}
		if _, cst, _ := waitStatus(sc, pl, id, []string{"cancelled", "complete", "rejected"}, 10*time.Second); cst == "" {
			halt("order %s did not end after cancel", id)
		}
		time.Sleep(time.Second) // order-book rate limit
		st, filled, avg, _ = bookFill(sc, id)
	}
	log.Printf("   order %s ended %s, filled %d @ ₹%s", id, st, filled, rupees(avg))
	return filled, avg
}

// runFill buys qty with a marketable LIMIT, times the fill, then sells
// what filled. It halts rather than leave an unknown position.
func runFill(sc *smartconnect.SmartConnect, pl *pushLog, o fillOpts, i int) fillRound {
	var r fillRound
	r.ltp = ltpPaise(sc, o.exch, o.token)
	if r.ltp <= 0 {
		halt("round %d: no LTP for %s", i, o.symbol)
	}
	bp := buyLimit(r.ltp, o.over)
	log.Printf("round %d: LTP ₹%s → BUY %d %s LIMIT ₹%s", i, rupees(r.ltp), o.qty, o.symbol, rupees(bp))

	t0 := time.Now()
	buyID, err := sc.PlaceOrder(o.order("BUY", "LIMIT", bp, o.qty))
	t1 := time.Now()
	if err != nil {
		halt("round %d: BUY place: %v (the order may exist)", i, err)
	}
	r.buySendAck = t1.Sub(t0)
	tf, st, src := waitStatus(sc, pl, buyID, []string{"complete", "rejected", "cancelled"}, 5*time.Second)
	if st == "complete" {
		r.buyAckFill, r.buySendFill = tf.Sub(t1), tf.Sub(t0)
		log.Printf("   BUY %s filled (%s): send→ack %s, ack→fill %s, send→fill %s",
			buyID, src, ms(r.buySendAck), ms(r.buyAckFill), ms(r.buySendFill))
	} else {
		log.Printf("   BUY %s not filled in 5 s (%q): cancelling", buyID, st)
	}
	time.Sleep(time.Second) // order-book rate limit
	r.qty, r.buyAvg = endOrder(sc, pl, buyID)
	if r.qty == 0 {
		return r
	}

	// Sell what filled: marketable LIMIT, then MARKET for any rest.
	left := r.qty
	var got, value int64
	for _, typ := range []string{"LIMIT", "MARKET"} {
		ltp := ltpPaise(sc, o.exch, o.token)
		if ltp <= 0 {
			ltp = r.buyAvg
		}
		sp := sellLimit(ltp, o.over)
		log.Printf("   SELL %d %s %s ₹%s", left, o.symbol, typ, rupees(sp))
		s0 := time.Now()
		id, err := sc.PlaceOrder(o.order("SELL", typ, sp, left))
		if err != nil {
			halt("SELL place: %v — you may hold %d %s", err, left, o.symbol)
		}
		ts, sst, _ := waitStatus(sc, pl, id, []string{"complete", "rejected", "cancelled"}, 5*time.Second)
		if sst == "complete" && typ == "LIMIT" {
			r.sellSendFill = ts.Sub(s0)
		}
		time.Sleep(time.Second)
		q, avg := endOrder(sc, pl, id)
		got += q
		value += q * avg
		left -= q
		if left == 0 {
			break
		}
		if sst == "rejected" && typ == "MARKET" {
			break
		}
	}
	if left > 0 {
		halt("SELL incomplete: you still hold %d %s", left, o.symbol)
	}
	if got > 0 {
		r.sellAvg = value / got
	}
	log.Printf("   round %d flat: bought @ ₹%s, sold @ ₹%s, sell send→fill %s, P&L ₹%s (before charges)",
		i, rupees(r.buyAvg), rupees(r.sellAvg), ms(r.sellSendFill), signedRupees((r.sellAvg-r.buyAvg)*r.qty))
	return r
}

func signedRupees(p int64) string {
	if p < 0 {
		return "-" + rupees(-p)
	}
	return rupees(p)
}

func printFillSummary(rs []fillRound, qty int64) {
	fmt.Println()
	fmt.Printf("%-16s %8s %8s %8s\n", "step", "min", "median", "max")
	for _, s := range []struct {
		name string
		get  func(fillRound) time.Duration
	}{
		{"buy send→ack", func(r fillRound) time.Duration { return r.buySendAck }},
		{"buy ack→fill", func(r fillRound) time.Duration { return r.buyAckFill }},
		{"buy send→fill", func(r fillRound) time.Duration { return r.buySendFill }},
		{"sell send→fill", func(r fillRound) time.Duration { return r.sellSendFill }},
	} {
		var v []time.Duration
		for _, r := range rs {
			if d := s.get(r); d > 0 {
				v = append(v, d)
			}
		}
		if len(v) == 0 {
			fmt.Printf("%-16s %8s\n", s.name, "-")
			continue
		}
		slices.Sort(v)
		fmt.Printf("%-16s %8s %8s %8s\n", s.name, ms(v[0]), ms(v[len(v)/2]), ms(v[len(v)-1]))
	}
	var pnl int64
	for _, r := range rs {
		pnl += (r.sellAvg - r.buyAvg) * r.qty
		if r.qty > 0 {
			fmt.Printf("slippage: LTP ₹%s → bought ₹%s (%+d paise)\n", rupees(r.ltp), rupees(r.buyAvg), r.buyAvg-r.ltp)
		}
	}
	fmt.Printf("total P&L ₹%s before brokerage and charges\n", signedRupees(pnl))
}
