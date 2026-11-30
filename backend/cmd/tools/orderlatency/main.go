// orderlatency measures how long Angel One takes to take an order: it
// places a real LIMIT BUY priced far under the market (it cannot fill in
// the second it lives), times each step, and cancels it.
//
// Angel One has no test environment: the order is real and reaches the
// exchange. The tool asks for the real-money flag and confirmation.
//
//	go run ./cmd/tools/orderlatency --i-understand-real-money \
//	    -symbol NIFTY02DEC2526000CE -token 12345 -qty 75 [-exch NFO] [-below 20] [-n 3]
//
// Times reported per round:
//
//	send→ack        PlaceOrder HTTP call until Angel returns the order id
//	ack→open        order id until the order-status push says "open" (at the exchange)
//	cancel send→ack CancelOrder HTTP call
//	cancel→done     cancel sent until the push (or order book) says "cancelled"
//
// Latency depends on where this runs: run it where production runs to
// measure the production path.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"trading-systemv1/internal/clockcheck"
	"trading-systemv1/internal/realmoney"
	"trading-systemv1/pkg/smartconnect"

	"github.com/joho/godotenv"
	"github.com/pquerna/otp/totp"
)

// maxPricePct: the order price must stay under this % of the LTP.
const maxPricePct = 85

// tickPaise is the option tick (₹0.05).
const tickPaise = 5

// testPrice is the order price in paise: below% under ltp, rounded down to
// the tick. It refuses an unknown LTP and a price at or above maxPricePct%
// of it (the order must not fill).
func testPrice(ltpPaise, belowPct int64) (int64, error) {
	if ltpPaise <= 0 {
		return 0, fmt.Errorf("no LTP")
	}
	p := ltpPaise * (100 - belowPct) / 100
	p -= p % tickPaise
	if p <= 0 {
		return 0, fmt.Errorf("price %d paise from LTP %d and below %d%%", p, ltpPaise, belowPct)
	}
	if p*100 >= ltpPaise*maxPricePct {
		return 0, fmt.Errorf("price ₹%s is %d%% or more of LTP ₹%s: could fill", rupees(p), maxPricePct, rupees(ltpPaise))
	}
	return p, nil
}

func rupees(p int64) string { return fmt.Sprintf("%d.%02d", p/100, p%100) }

// pushLog keeps the arrival time of each status pushed for each order.
type pushLog struct {
	mu   sync.Mutex
	seen map[string]map[string]time.Time // order id → status → first arrival
	exch map[string]string               // order id → last exchorderupdatetime
	ch   chan struct{}
}

func (p *pushLog) add(row map[string]any) {
	id := fmt.Sprint(row["orderid"])
	st := strings.ToLower(fmt.Sprint(row["orderstatus"]))
	now := time.Now()
	p.mu.Lock()
	if p.seen[id] == nil {
		p.seen[id] = map[string]time.Time{}
	}
	if _, ok := p.seen[id][st]; !ok {
		p.seen[id][st] = now
	}
	if t := fmt.Sprint(row["exchorderupdatetime"]); t != "" && t != "<nil>" {
		p.exch[id] = t
	}
	p.mu.Unlock()
	select {
	case p.ch <- struct{}{}:
	default:
	}
	log.Printf("   push %s: %s (filled %v)", id, st, row["filledshares"])
}

func (p *pushLog) at(id, status string) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.seen[id][status]
	return t, ok
}

func (p *pushLog) filled(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.seen[id]["complete"]
	return ok
}

// bookStatus reads one order's status and filled qty from the order book.
func bookStatus(sc *smartconnect.SmartConnect, id string) (string, int64) {
	res, err := sc.OrderBook()
	if err != nil {
		return "", 0
	}
	rows, _ := res["data"].([]any)
	for _, r := range rows {
		m, _ := r.(map[string]any)
		if fmt.Sprint(m["orderid"]) == id {
			q, _ := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(m["filledshares"])), 10, 64)
			return strings.ToLower(fmt.Sprint(m["orderstatus"])), q
		}
	}
	return "", 0
}

// waitStatus waits for status on id: from the push, or from the order book
// read every second (Angel limits order-book reads). It returns the time it was seen and the source.
func waitStatus(sc *smartconnect.SmartConnect, pl *pushLog, id string, want []string, d time.Duration) (time.Time, string, string) {
	end := time.Now().Add(d)
	nextBook := time.Now().Add(time.Second)
	for time.Now().Before(end) {
		for _, w := range want {
			if t, ok := pl.at(id, w); ok {
				return t, w, "push"
			}
		}
		if time.Now().After(nextBook) {
			nextBook = time.Now().Add(time.Second)
			if st, _ := bookStatus(sc, id); slices.Contains(want, st) {
				return time.Now(), st, "book"
			}
		}
		select {
		case <-pl.ch:
		case <-time.After(50 * time.Millisecond):
		}
	}
	return time.Time{}, "", ""
}

func ltpPaise(sc *smartconnect.SmartConnect, exch, token string) int64 {
	res, err := sc.GetMarketData("LTP", map[string][]string{exch: {token}})
	if err != nil {
		log.Printf("LTP: %v", err)
		return 0
	}
	data, _ := res["data"].(map[string]any)
	fetched, _ := data["fetched"].([]any)
	for _, f := range fetched {
		m, _ := f.(map[string]any)
		if v, ok := m["ltp"].(float64); ok {
			return int64(math.Round(v * 100))
		}
	}
	return 0
}

type round struct{ sendAck, ackOpen, cancelAck, cancelDone time.Duration }

func main() {
	what := "places real LIMIT BUY orders far under the market and cancels them"
	if slices.Contains(os.Args[1:], "-fill") || slices.Contains(os.Args[1:], "--fill") {
		what = "BUYS and SELLS real options until filled (spread + charges each round, ~₹40–100 per lot)"
	}
	var args []string
	if slices.Contains(os.Args[1:], "-dry") || slices.Contains(os.Args[1:], "--dry") {
		args = os.Args[1:] // places no order: no real-money prompt
	} else {
		args = realmoney.Confirm(what)
	}
	fs := flag.NewFlagSet("orderlatency", flag.ExitOnError)
	exch := fs.String("exch", "NFO", "exchange segment")
	symbol := fs.String("symbol", "", "trading symbol, e.g. NIFTY02DEC2526000CE")
	token := fs.String("token", "", "symbol token")
	qty := fs.Int64("qty", 0, "quantity (one lot)")
	below := fs.Int64("below", 20, "% under LTP")
	n := fs.Int("n", 3, "rounds")
	gap := fs.Duration("gap", 3*time.Second, "pause between rounds")
	product := fs.String("product", "", "product type (default STRAT_FNO_PRODUCT_TYPE or CARRYFORWARD)")
	dry := fs.Bool("dry", false, "log in, read LTP, network and order socket; place no order")
	fill := fs.Bool("fill", false, "buy a marketable LIMIT, time the fill, then sell it")
	over := fs.Int64("over", 200, "fill mode: BUY LIMIT this many paise over LTP (SELL as far under)")
	_ = fs.Parse(args)
	nSet := false
	fs.Visit(func(f *flag.Flag) { nSet = nSet || f.Name == "n" })
	if *fill && !nSet {
		*n = 1
	}
	if *fill && (*over <= 0 || *over > maxOverPaise) {
		log.Fatalf("-over %d: must be 1..%d paise", *over, maxOverPaise)
	}
	if *symbol == "" || *token == "" || *qty <= 0 {
		fs.Usage()
		os.Exit(2)
	}

	for _, p := range []string{".env.prod", "../.env.prod", ".env", "../.env"} {
		if _, err := os.Stat(p); err == nil {
			_ = godotenv.Load(p)
			break
		}
	}
	if *product == "" {
		*product = os.Getenv("STRAT_FNO_PRODUCT_TYPE")
		if *product == "" {
			*product = "CARRYFORWARD"
		}
	}
	apiKey, client := os.Getenv("ANGEL_API_KEY"), os.Getenv("ANGEL_CLIENT_CODE")
	pass, secret := os.Getenv("ANGEL_PASSWORD"), os.Getenv("ANGEL_TOTP_SECRET")
	if apiKey == "" || client == "" || pass == "" || secret == "" {
		log.Fatal("missing Angel One credentials")
	}

	if r, err := clockcheck.Best(context.Background(), "time.google.com", 4); err == nil {
		log.Printf("🕒 %s (push arrival times are this host's clock)", r)
	}

	sc := smartconnect.NewSmartConnect(smartconnect.Config{APIKey: apiKey})
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		log.Fatalf("TOTP: %v", err)
	}
	if _, err := sc.GenerateSession(client, pass, code); err != nil {
		log.Fatalf("login: %v", err)
	}
	log.Printf("✅ logged in")
	if rtt, err := netRTT("apiconnect.angelone.in:443", 5); err == nil {
		log.Printf("🌐 network round trip to Angel API: %s (min of 5 TCP connects). From a Mumbai server it is ~1–5 ms: subtract the difference from each send→ack / cancel / sell figure.", ms(rtt))
	} else {
		log.Printf("🌐 network round trip: %v", err)
	}

	pl := &pushLog{seen: map[string]map[string]time.Time{}, exch: map[string]string{}, ch: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := smartconnect.NewOrderStream(sc.GetAccessToken, pl.add)
	up := make(chan struct{}, 1)
	stream.OnState = func(ok bool) {
		if ok {
			select {
			case up <- struct{}{}:
			default:
			}
		}
	}
	go stream.Run(ctx)
	select {
	case <-up:
		log.Printf("✅ order-status socket up")
	case <-time.After(10 * time.Second):
		log.Printf("⚠️ order-status socket not up: exchange times from the order book only (1 s steps)")
	}

	if *dry {
		ltp := ltpPaise(sc, *exch, *token)
		log.Printf("dry run: LTP %s ₹%s", *symbol, rupees(ltp))
		if *fill {
			log.Printf("dry run: would BUY %d LIMIT ₹%s, then SELL LIMIT ₹%s", *qty, rupees(buyLimit(ltp, *over)), rupees(sellLimit(ltp, *over)))
		} else if p, err := testPrice(ltp, *below); err == nil {
			log.Printf("dry run: would BUY %d LIMIT ₹%s and cancel it", *qty, rupees(p))
		} else {
			log.Printf("dry run: %v", err)
		}
		log.Printf("dry run: no order placed")
		return
	}

	if *fill {
		o := fillOpts{exch: *exch, symbol: *symbol, token: *token, product: *product, qty: *qty, over: *over}
		var rs []fillRound
		for i := 1; i <= *n; i++ {
			if i > 1 {
				time.Sleep(*gap)
			}
			rs = append(rs, runFill(sc, pl, o, i))
		}
		printFillSummary(rs, *qty)
		return
	}

	var rounds []round
	for i := 1; i <= *n; i++ {
		if i > 1 {
			time.Sleep(*gap)
		}
		ltp := ltpPaise(sc, *exch, *token)
		price, err := testPrice(ltp, *below)
		if err != nil {
			log.Fatalf("round %d: %v", i, err)
		}
		log.Printf("round %d: LTP ₹%s → BUY %d %s LIMIT ₹%s", i, rupees(ltp), *qty, *symbol, rupees(price))

		params := map[string]any{
			"variety": "NORMAL", "tradingsymbol": *symbol, "symboltoken": *token,
			"transactiontype": "BUY", "exchange": *exch, "ordertype": "LIMIT",
			"producttype": *product, "duration": "DAY",
			"price": rupees(price), "quantity": strconv.FormatInt(*qty, 10),
		}
		t0 := time.Now()
		id, err := sc.PlaceOrder(params)
		t1 := time.Now()
		if err != nil {
			log.Fatalf("round %d: place: %v — check the order book (go run ./cmd/tools/listorders)", i, err)
		}
		var r round
		r.sendAck = t1.Sub(t0)

		tOpen, st, src := waitStatus(sc, pl, id, []string{"open", "rejected", "complete", "cancelled"}, 5*time.Second)
		switch {
		case st == "":
			log.Printf("   ⚠️ no open status in 5 s")
		case st != "open":
			log.Printf("   ⚠️ order %s %s (%s)", id, st, src)
		default:
			r.ackOpen = tOpen.Sub(t1)
		}
		if st == "complete" || pl.filled(id) {
			log.Fatalf("🚨 ORDER %s FILLED: you hold %d %s. No automatic sell; decide and act.", id, *qty, *symbol)
		}

		if st != "rejected" && st != "cancelled" {
			c0 := time.Now()
			if _, err := sc.CancelOrder(id, "NORMAL"); err != nil {
				log.Printf("   🚨 cancel: %v", err)
			}
			c1 := time.Now()
			r.cancelAck = c1.Sub(c0)
			tc, cst, csrc := waitStatus(sc, pl, id, []string{"cancelled", "complete"}, 10*time.Second)
			if st, q := bookStatus(sc, id); cst == "complete" || q > 0 || st == "complete" {
				log.Fatalf("🚨 ORDER %s FILLED before the cancel: you hold %d %s. No automatic sell; decide and act.", id, *qty, *symbol)
			}
			if cst == "" {
				log.Fatalf("🚨 order %s cancel not confirmed in 10 s. Check it: go run ./cmd/tools/cancelorder %s %s", id, realmoney.Flag, id)
			}
			r.cancelDone = tc.Sub(c0)
			log.Printf("   cancelled (%s)", csrc)
		}
		pl.mu.Lock()
		exchT := pl.exch[id]
		pl.mu.Unlock()
		log.Printf("   order %s: send→ack %s | ack→open %s (%s) | cancel send→ack %s | cancel→done %s | exchange time %s",
			id, ms(r.sendAck), ms(r.ackOpen), src, ms(r.cancelAck), ms(r.cancelDone), exchT)
		rounds = append(rounds, r)
	}

	fmt.Println()
	fmt.Printf("%-16s %8s %8s %8s\n", "step", "min", "median", "max")
	for _, s := range []struct {
		name string
		get  func(round) time.Duration
	}{
		{"send→ack", func(r round) time.Duration { return r.sendAck }},
		{"ack→open", func(r round) time.Duration { return r.ackOpen }},
		{"cancel send→ack", func(r round) time.Duration { return r.cancelAck }},
		{"cancel→done", func(r round) time.Duration { return r.cancelDone }},
	} {
		var v []time.Duration
		for _, r := range rounds {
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
}

// netRTT is the shortest of n TCP connects to addr: one network round
// trip, without TLS or Angel's processing.
func netRTT(addr string, n int) (time.Duration, error) {
	var best time.Duration
	var lastErr error
	for range n {
		t0 := time.Now()
		c, err := net.DialTimeout("tcp", addr, 3*time.Second)
		d := time.Since(t0)
		if err != nil {
			lastErr = err
			continue
		}
		c.Close()
		if best == 0 || d < best {
			best = d
		}
	}
	if best == 0 {
		return 0, lastErr
	}
	return best, nil
}

func ms(d time.Duration) string {
	if d <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.0fms", float64(d.Microseconds())/1000)
}
