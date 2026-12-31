package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	goredis "github.com/go-redis/redis/v8"
	"github.com/gorilla/websocket"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/metrics"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/underlying"

	_ "github.com/mattn/go-sqlite3"
)

// allowedOrigins holds the configured allowed origins, parsed from ALLOWED_ORIGINS env var.
// Default "*" allows all origins (for development). Set to comma-separated origins in production.
var allowedOrigins = parseAllowedOrigins(os.Getenv("ALLOWED_ORIGINS"))

func parseAllowedOrigins(s string) []string {
	if s == "" {
		return []string{"*"}
	}
	var origins []string
	for _, o := range strings.Split(s, ",") {
		o = strings.TrimSpace(o)
		if o != "" {
			origins = append(origins, o)
		}
	}
	if len(origins) == 0 {
		return []string{"*"}
	}
	return origins
}

func checkOrigin(r *http.Request) bool {
	for _, o := range allowedOrigins {
		if o == "*" {
			return true
		}
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // non-browser requests
	}
	for _, o := range allowedOrigins {
		if o == origin {
			return true
		}
	}
	log.Printf("[api_gateway] rejected WS origin: %s", origin)
	return false
}

var upgrader = websocket.Upgrader{
	CheckOrigin:       checkOrigin,
	EnableCompression: true,
}

// SetCORS sets CORS headers for REST endpoints.
// If ALLOWED_ORIGINS is specific, reflect only allowed request origins.
func SetCORS(w http.ResponseWriter, r *http.Request) {
	allowAny := false
	for _, o := range allowedOrigins {
		if o == "*" {
			allowAny = true
			break
		}
	}

	if allowAny {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	} else {
		reqOrigin := strings.TrimSpace(r.Header.Get("Origin"))
		for _, o := range allowedOrigins {
			if reqOrigin != "" && reqOrigin == o {
				w.Header().Set("Access-Control-Allow-Origin", o)
				w.Header().Set("Vary", "Origin")
				break
			}
		}
	}

	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
}

// RegisterRoutes registers all HTTP routes on the provided mux.
func RegisterRoutes(mux *http.ServeMux, hub *Hub, rdb *goredis.Client, ctx context.Context, tfs []int, tokenKeys, indicators []string, processStart time.Time, accountSvc *AccountService) {
	journalPaths := resolveSignalJournalPaths()
	logJournalPaths := resolveSignalLogJournalPaths()
	dailyAnalytics := NewDailyAnalyticsService(journalPaths, nil)
	if dailyAnalytics.LedgerPath = os.Getenv("STRAT_PNL_DB_PATH"); dailyAnalytics.LedgerPath == "" {
		dailyAnalytics.LedgerPath = "data/pnl.db"
	}

	// WebSocket endpoint
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Printf("[api_gateway] ws upgrade error: %v", err)
			return
		}
		lastTS := r.URL.Query().Get("last_ts")
		hub.HandleWSRequest(conn, lastTS)
	})

	// REST: latest indicator values
	mux.HandleFunc("/api/indicators/latest", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		latest := hub.GetLatestAll()
		json.NewEncoder(w).Encode(latest)
	})

	// REST: available timeframes
	mux.HandleFunc("/api/tfs", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		tfList := make([]TFInfo, len(tfs))
		for i, tf := range tfs {
			tfList[i] = TFInfo{Seconds: tf, Label: TFLabel(tf)}
		}
		json.NewEncoder(w).Encode(tfList)
	})

	// REST: config
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"tfs":        tfs,
			"tokens":     tokenKeys,
			"indicators": indicators,
		})
	})

	// REST: GET/POST /api/indicators/active
	mux.HandleFunc("/api/indicators/active", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		if r.Method == "POST" {
			var req ActiveConfig
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, `{"error":"invalid JSON"}`, http.StatusBadRequest)
				return
			}
			hub.SetActiveConfig(req)
			log.Printf("[api_gateway] active config updated: %d entries", len(req.Entries))

			// Publish unique indicator specs to Redis for indengine dynamic reload
			seen := make(map[string]bool)
			var specs []string
			for _, entry := range req.Entries {
				parts := strings.SplitN(entry.Name, "_", 2)
				if len(parts) == 2 {
					spec := parts[0] + ":" + parts[1]
					if !seen[spec] {
						seen[spec] = true
						specs = append(specs, spec)
					}
				}
			}
			if len(specs) > 0 {
				payload := strings.Join(specs, ",")
				if err := rdb.Publish(ctx, model.IndicatorConfigChannel, payload).Err(); err != nil {
					log.Printf("[api_gateway] WARNING: failed to publish config:indicators: %v", err)
				} else {
					log.Printf("[api_gateway] published indicator config to indengine: %s", payload)
				}
			}

			json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
			return
		}

		// GET
		json.NewEncoder(w).Encode(hub.GetActiveConfig())
	})

	// REST: system metrics snapshot
	mux.HandleFunc("/api/metrics", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		m := CollectMetrics(processStart)
		if v, ok := ReadIndicatorLatency(r.Context(), rdb); ok {
			m.IndicatorMs = v
		}
		if hub.Latency != nil {
			m.LatencyP50, m.LatencyP95, m.LatencyP99 = hub.Latency.Percentiles()
			m.LatencySamples = hub.Latency.Count()
		}
		FillServiceMetrics(r.Context(), &m, rdb, hub.Heartbeats)
		json.NewEncoder(w).Encode(m)
	})

	// REST: historical candles from Redis streams
	mux.HandleFunc("/api/candles", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")

		tfStr := r.URL.Query().Get("tf")
		token := r.URL.Query().Get("token")
		limitStr := r.URL.Query().Get("limit")
		beforeStr := r.URL.Query().Get("before")

		if tfStr == "" {
			tfStr = "60"
		}
		tfVal, _ := strconv.Atoi(tfStr)
		if tfVal <= 0 {
			tfVal = 60
		}

		limit := 200
		if limitStr != "" {
			if l, err := strconv.Atoi(limitStr); err == nil && l > 0 && l <= 1000 {
				limit = l
			}
		}

		if token == "" && len(tokenKeys) > 0 {
			token = tokenKeys[0]
		}

		streamKey := fmt.Sprintf("candle:%ds:%s", tfVal, token)

		// Stream IDs are write times, which trail the candle ts by about one TF,
		// so the ID bound is loosened by a TF and the ts filter below is exact.
		upperBound := "+"
		var before time.Time
		if beforeStr != "" {
			if t, err := time.Parse(time.RFC3339Nano, beforeStr); err == nil {
				before = t
				upperBound = fmt.Sprintf("%d-0", t.UnixMilli()+int64(tfVal)*1000)
			}
		}

		msgs, err := rdb.XRevRangeN(ctx, streamKey, upperBound, "-", int64(limit)).Result()
		if err != nil {
			json.NewEncoder(w).Encode([]interface{}{})
			return
		}

		// Reverse to chronological order
		for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
			msgs[i], msgs[j] = msgs[j], msgs[i]
		}

		candles := make([]CandleOut, 0, len(msgs))
		for _, msg := range msgs {
			dataStr, ok := msg.Values["data"].(string)
			if !ok {
				continue
			}
			var c CandleOut
			if err := json.Unmarshal([]byte(dataStr), &c); err != nil {
				continue
			}
			c.TF = tfVal
			if c.TS == "" {
				continue
			}
			if !before.IsZero() {
				if ts, err := time.Parse(time.RFC3339Nano, c.TS); err != nil || !ts.Before(before) {
					continue
				}
			}
			candles = append(candles, c)
		}

		// SQLite backfill when Redis has fewer candles than requested,
		// then the MEGA archive for history older than the local window.
		parts := strings.SplitN(token, ":", 2)
		if len(candles) < limit && hub.CandleReader != nil && len(parts) == 2 {
			sqlCandles, sqlErr := readCandlesBefore(hub.CandleReader, parts[0], parts[1], tfVal, before, limit)
			if sqlErr == nil && len(sqlCandles) > 0 {
				candles = mergeTFCandles(candles, sqlCandles, parts[0], parts[1], tfVal, limit)
			}
		}
		if len(candles) < limit && hub.ColdCandles != nil && len(parts) == 2 {
			sort.Slice(candles, func(i, j int) bool { return candles[i].TS < candles[j].TS })
			cold, coldErr := hub.ColdCandles.ReadTFCandlesBefore(parts[0], parts[1], tfVal,
				coldBeforeTS(candles, before), limit-len(candles))
			if coldErr == nil && len(cold) > 0 {
				candles = mergeTFCandles(candles, cold, parts[0], parts[1], tfVal, limit)
			}
		}

		json.NewEncoder(w).Encode(candles)
	})

	// REST: historical indicator values from Redis streams
	mux.HandleFunc("/api/indicators/history", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")

		name := r.URL.Query().Get("name")
		tfStr := r.URL.Query().Get("tf")
		token := r.URL.Query().Get("token")
		limitStr := r.URL.Query().Get("limit")

		if name == "" || tfStr == "" {
			json.NewEncoder(w).Encode([]interface{}{})
			return
		}
		tfVal, _ := strconv.Atoi(tfStr)
		if tfVal <= 0 {
			tfVal = 60
		}
		limit := 300
		if limitStr != "" {
			if l, err := strconv.Atoi(limitStr); err == nil && l > 0 && l <= 1000 {
				limit = l
			}
		}
		if token == "" && len(tokenKeys) > 0 {
			token = tokenKeys[0]
		}

		streamKey := fmt.Sprintf("ind:%s:%ds:%s", name, tfVal, token)

		upperBound := "+"
		if beforeStr := r.URL.Query().Get("before"); beforeStr != "" {
			if t, err := time.Parse(time.RFC3339Nano, beforeStr); err == nil {
				upperBound = fmt.Sprintf("%d-0", t.UnixMilli()-1)
			} else if t, err := time.Parse(time.RFC3339, beforeStr); err == nil {
				upperBound = fmt.Sprintf("%d-0", t.UnixMilli()-1)
			}
		}

		msgs, err := rdb.XRevRangeN(ctx, streamKey, upperBound, "-", int64(limit)).Result()
		if err != nil {
			json.NewEncoder(w).Encode([]interface{}{})
			return
		}
		// Reverse to chronological order
		for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
			msgs[i], msgs[j] = msgs[j], msgs[i]
		}

		points := make([]IndPoint, 0, len(msgs))
		for _, msg := range msgs {
			dataStr, ok := msg.Values["data"].(string)
			if !ok {
				continue
			}
			var p struct {
				Value float64 `json:"value"`
				TS    string  `json:"ts"`
				Ready bool    `json:"ready"`
			}
			if err := json.Unmarshal([]byte(dataStr), &p); err != nil {
				continue
			}
			if p.Ready && p.TS != "" {
				points = append(points, IndPoint{Value: p.Value, TS: p.TS, Ready: p.Ready})
			}
		}

		json.NewEncoder(w).Encode(points)
	})

	// REST: gap backfill — returns buffered envelopes for a channel between from_seq and to_seq
	mux.HandleFunc("/api/missed", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		channel := r.URL.Query().Get("channel")
		fromStr := r.URL.Query().Get("from_seq")
		toStr := r.URL.Query().Get("to_seq")

		if channel == "" || fromStr == "" || toStr == "" {
			http.Error(w, `{"error":"channel, from_seq, and to_seq are required"}`, http.StatusBadRequest)
			return
		}

		fromSeq, err := strconv.ParseInt(fromStr, 10, 64)
		if err != nil {
			http.Error(w, `{"error":"invalid from_seq"}`, http.StatusBadRequest)
			return
		}
		toSeq, err := strconv.ParseInt(toStr, 10, 64)
		if err != nil {
			http.Error(w, `{"error":"invalid to_seq"}`, http.StatusBadRequest)
			return
		}

		if fromSeq > toSeq {
			http.Error(w, `{"error":"from_seq must be <= to_seq"}`, http.StatusBadRequest)
			return
		}

		json.NewEncoder(w).Encode(buildMissedResponse(hub, channel, fromSeq, toSeq, r.URL.Query().Get("epoch")))
	})

	// REST: strategy signals from SQLite journal
	mux.HandleFunc("/api/signals", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		limit := 50
		if l := r.URL.Query().Get("limit"); l != "" {
			if n, err := strconv.Atoi(l); err == nil && n > 0 && n <= 1000 {
				limit = n
			}
		}
		strategyFilter := r.URL.Query().Get("strategy")

		// Read signals from ALL journal SQLite databases.
		// stratengine_ind writes to STRAT_IND_JOURNAL_PATH and stratengine writes
		// to STRAT_JOURNAL_PATH. Query both and merge results.
		type signalRecord struct {
			ID          int64  `json:"id"`
			Strategy    string `json:"strategy"`
			Action      string `json:"action"`
			Side        string `json:"side"`
			MarketState string `json:"market_state"`
			Token       string `json:"token"`
			Exchange    string `json:"exchange"`
			Reason      string `json:"reason"`
			EMAValues   string `json:"ema_values"`
			Price       int64  `json:"price"`
			Qty         int64  `json:"qty"`
			LiveMode    bool   `json:"live_mode"`
			ProfitCap   bool   `json:"profit_cap"`
			FNOToken    string `json:"fno_token,omitempty"`
			FNOSymbol   string `json:"fno_symbol,omitempty"`
			CandleTS    string `json:"candle_ts"`
			CreatedAt   string `json:"created_at"`
			// Filled: for a BUY and the EXIT closing it, whether the
			// executor bought it (P&L ledger); absent when unknown.
			Filled *bool `json:"filled,omitempty"`
		}

		var allRecords []signalRecord

		for _, jPath := range logJournalPaths {
			db, err := openSignalDB(jPath)
			if err != nil {
				logJournalErr(jPath, err)
				continue
			}
			rows, err := querySignalRowsForAPI(db, limit, strategyFilter)
			if err != nil {
				logJournalErr(jPath, err)
				db.Close()
				continue
			}
			for rows.Next() {
				var r signalRecord
				var liveModeInt, profitCapInt int
				if err := rows.Scan(&r.ID, &r.Strategy, &r.Action, &r.Side, &r.MarketState, &r.Token, &r.Exchange,
					&r.Reason, &r.EMAValues, &r.Price, &r.Qty, &liveModeInt, &profitCapInt, &r.FNOToken, &r.FNOSymbol, &r.CandleTS, &r.CreatedAt); err != nil {
					continue
				}
				r.LiveMode = liveModeInt == 1
				r.ProfitCap = profitCapInt == 1
				allRecords = append(allRecords, r)
			}
			rows.Close()
			db.Close()
		}

		// Sort by created_at descending and cap at limit
		sort.Slice(allRecords, func(i, j int) bool {
			return allRecords[i].CreatedAt > allRecords[j].CreatedAt
		})
		if len(allRecords) > limit {
			allRecords = allRecords[:limit]
		}
		if allRecords == nil {
			allRecords = []signalRecord{}
		}
		if n := len(allRecords); n > 0 {
			if oldest, err := time.Parse(time.RFC3339Nano, allRecords[n-1].CreatedAt); err == nil {
				rows := make([]fillRow, n)
				for i := range allRecords {
					r := &allRecords[i]
					rows[i] = fillRow{Strategy: r.Strategy, Action: r.Action, Side: r.Side, FNOToken: r.FNOToken, CreatedAt: r.CreatedAt, Filled: &r.Filled}
				}
				markSignalFills(dailyAnalytics.signalFills(oldest), rows)
			}
		}
		json.NewEncoder(w).Encode(allRecords)
	})

	// REST: Telegram calls (tgsignal health + latest messages read)
	mux.HandleFunc("/api/telegram", makeTelegramHandler(rdb, ctx))
	// Followed Telegram channels: list (GET) and edit (POST, TG_ADMIN_PIN).
	mux.HandleFunc("/api/telegram/channels", makeTGChannelsHandler(redisTGChannelStore{rdb}, strings.TrimSpace(os.Getenv("TG_ADMIN_PIN"))))
	registerTGLLMRoutes(mux, newTGLLM(rdb))
	mux.HandleFunc("/api/telegram/lexlearn", makeTGLexLearnHandler(redisLexStore{rdb}, strings.TrimSpace(os.Getenv("TG_ADMIN_PIN"))))

	// REST: P&L summary from stratengine
	mux.HandleFunc("/api/pnl", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		val, err := rdb.Get(ctx, model.PnLKey).Result()
		if err != nil {
			json.NewEncoder(w).Encode(map[string]interface{}{
				"realized_pnl": 0, "total_trades": 0, "wins": 0, "losses": 0,
				"win_rate": 0, "open_positions": 0, "total_exposure": 0,
			})
			return
		}
		w.Write([]byte(val))
	})
	mux.HandleFunc("/api/pnl/daily", makeDailyPnLHandler(dailyAnalytics.DailyPnL))
	mux.HandleFunc("/api/orders/daily", makeDailyOrdersHandler(dailyAnalytics.DailyOrders))

	// REST: account balance and orders (Angel One integration)
	if accountSvc != nil {
		mux.HandleFunc("/api/account/balance", makeAccountBalanceHandler(accountSvc))
		mux.HandleFunc("/api/account/orders", makeLastOrdersHandler(accountSvc))
		mux.HandleFunc("/api/account/profile", makeUserProfileHandler(accountSvc))
		mux.HandleFunc("/api/account/session-health", makeSessionHealthHandler(accountSvc))
		mux.HandleFunc("/api/broker/latency", makeBrokerLatencyHandler(newBrokerLatency(accountSvc)))
		log.Println("✅ Account routes registered")
	}

	// REST: option chain + on-click option charts (1-day Redis cache, live lease)
	registerOptionRoutes(mux, rdb, accountSvc)

	// REST: comprehensive session health (all services)
	mux.HandleFunc("/api/sessions/health", makeAllSessionsHealthHandler(rdb, ctx, accountSvc))

	// REST: trading configuration
	tradingBackup := newTradingBackup()
	go restoreTradingConfig(ctx, rdb, tradingBackup)
	mux.HandleFunc("/api/trading/config", makeTradingConfigHandler(rdb, ctx, tradingBackup))

	// REST: position commands (move SL/target of a paper trade, exit) → stratengine
	mux.HandleFunc("/api/positions/command", makePositionCommandHandler(strings.TrimSpace(os.Getenv("TG_ADMIN_PIN")) != "", func(c context.Context, payload string) error {
		return rdb.Publish(c, model.PositionCommandChannel, payload).Err()
	}))

	// REST: test whether Angel accepts the server's IP (no order) → stratengine
	mux.HandleFunc("/api/broker/ipcheck", makeIPCheckHandler(strings.TrimSpace(os.Getenv("TG_ADMIN_PIN")) != "", func(c context.Context) error {
		return rdb.Publish(c, model.IPCheckChannel, "1").Err()
	}))

	// REST: market status (holiday detection)
	mux.HandleFunc("/api/market-status", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")

		now := time.Now()
		isOpen := markethours.IsMarketOpen(now)
		holidayName, isHoliday := markethours.TodayHoliday(now)
		nextOpen := markethours.NextOpen(now)

		status := "open"
		if !isOpen {
			status = "closed"
			if isHoliday {
				status = "holiday"
			}
		}

		nextOpenIST := nextOpen.In(markethours.IST)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":        status,
			"isOpen":        isOpen,
			"isHoliday":     isHoliday,
			"holidayName":   holidayName,
			"nextOpen":      nextOpen.Format(time.RFC3339),
			"nextOpenLabel": nextOpenIST.Format("Mon 02 Jan, 3:04 PM"),
		})
	})

	// Health endpoint
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")

		redisOK := true
		if err := rdb.Ping(r.Context()).Err(); err != nil {
			redisOK = false
		}

		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":     "ok",
			"redis":      redisOK,
			"ws_clients": hub.ClientCount(),
			"uptime_sec": int64(time.Since(processStart).Seconds()),
			"ts":         time.Now().UTC().Format(time.RFC3339Nano),
		})
	})
}

// openSignalDB opens the strategy signal journal DB (read-only).
func openSignalDB(path string) (*sql.DB, error) {
	return sql.Open("sqlite3", path+"?mode=ro&_journal=WAL")
}

func querySignalRowsForAPI(db *sql.DB, limit int, strategy string) (*sql.Rows, error) {
	// Build optional WHERE clause for strategy filtering.
	whereClause := ""
	var args []interface{}
	if strategy != "" {
		whereClause = " WHERE strategy = ?"
		args = append(args, strategy)
	}
	args = append(args, limit)

	queries := []string{
		// Latest schema: traded option token + symbol.
		`SELECT id, strategy, action, COALESCE(side,''), COALESCE(market_state,''), token, exchange, reason,
		        COALESCE(ema_values,''), COALESCE(price,0),
		        CASE WHEN qty IS NULL OR qty <= 0 THEN 1 ELSE qty END,
		        COALESCE(live_mode,0), COALESCE(profit_cap,0),
		        COALESCE(fno_token,''), COALESCE(fno_symbol,''),
		        candle_ts, created_at
		 FROM signals` + whereClause + `
		 ORDER BY id DESC
		 LIMIT ?`,
		// Schema before fno columns: qty + market_state + live_mode + profit_cap.
		`SELECT id, strategy, action, COALESCE(side,''), COALESCE(market_state,''), token, exchange, reason,
		        COALESCE(ema_values,''), COALESCE(price,0),
		        CASE WHEN qty IS NULL OR qty <= 0 THEN 1 ELSE qty END,
		        COALESCE(live_mode,0), COALESCE(profit_cap,0),
		        '' AS fno_token, '' AS fno_symbol,
		        candle_ts, created_at
		 FROM signals` + whereClause + `
		 ORDER BY id DESC
		 LIMIT ?`,
		// Legacy schema without market_state.
		`SELECT id, strategy, action, COALESCE(side,''), '' AS market_state, token, exchange, reason,
		        COALESCE(ema_values,''), COALESCE(price,0),
		        CASE WHEN qty IS NULL OR qty <= 0 THEN 1 ELSE qty END,
		        COALESCE(live_mode,0), COALESCE(profit_cap,0),
		        '' AS fno_token, '' AS fno_symbol,
		        candle_ts, created_at
		 FROM signals` + whereClause + `
		 ORDER BY id DESC
		 LIMIT ?`,
		// Legacy schema without qty.
		`SELECT id, strategy, action, COALESCE(side,''), COALESCE(market_state,''), token, exchange, reason,
		        COALESCE(ema_values,''), COALESCE(price,0),
		        1 AS qty,
		        COALESCE(live_mode,0), COALESCE(profit_cap,0),
		        '' AS fno_token, '' AS fno_symbol,
		        candle_ts, created_at
		 FROM signals` + whereClause + `
		 ORDER BY id DESC
		 LIMIT ?`,
		// Oldest known schema without qty + market_state.
		`SELECT id, strategy, action, COALESCE(side,''), '' AS market_state, token, exchange, reason,
		        COALESCE(ema_values,''), COALESCE(price,0),
		        1 AS qty,
		        COALESCE(live_mode,0), COALESCE(profit_cap,0),
		        '' AS fno_token, '' AS fno_symbol,
		        candle_ts, created_at
		 FROM signals` + whereClause + `
		 ORDER BY id DESC
		 LIMIT ?`,
	}

	var lastErr error
	for _, q := range queries {
		rows, err := db.Query(q, args...)
		if err == nil {
			return rows, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// TradingConfig represents the trading configuration structure
type TradingConfig struct {
	LiveOrders      bool    `json:"liveOrders"`
	Quantity        int     `json:"quantity"`
	TargetProfitPct float64 `json:"targetProfitPct"`
	HardSLPct       float64 `json:"hardSLPct"`
	TrailSLPct      float64 `json:"trailSLPct"`
	TrailStartPct   float64 `json:"trailStartPct"`
	KillSwitch      bool    `json:"killSwitch"`
	// RealOrders: the dashboard's Real orders switch. On arms the Angel
	// session and lets Live channels place real orders; absent/false = paper
	// for everyone. Saved in MEGA with the rest.
	RealOrders       bool `json:"realOrders"`
	MaxDailyLoss     int  `json:"maxDailyLoss"`
	SkipFirstMinutes int  `json:"skipFirstMinutes"`
	SkipLastMinutes  int  `json:"skipLastMinutes"`
	// Lots per trade by index, paper and real; absent = 1 each.
	Lots map[string]int64 `json:"lots,omitempty"`
}

// keepStoredLots takes the stored config's lots when c was sent without
// them (a dashboard page from before the setting), so they are not lost.
func (c *TradingConfig) keepStoredLots(stored []byte) {
	if c.Lots != nil || len(stored) == 0 {
		return
	}
	var old TradingConfig
	if json.Unmarshal(stored, &old) == nil {
		c.Lots = old.Lots
	}
}

// checkTradingLots validates lots per trade against the exchange limits in
// stratengine's last snapshot (none: the general bound only).
func checkTradingLots(lots map[string]int64, stratSnapshot []byte) error {
	var snap struct {
		Lots []model.LotSetting `json:"lots"`
	}
	_ = json.Unmarshal(stratSnapshot, &snap)
	return model.CheckLots(lots, underlying.Known, snap.Lots)
}

// makeTradingConfigHandler creates a handler for GET/POST /api/trading/config
func makeTradingConfigHandler(rdb *goredis.Client, ctx context.Context, backup tradingBackup) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		if r.Method == "GET" {
			// Get current configuration from Redis
			val, err := rdb.Get(ctx, model.TradingConfigKey).Result()
			if err != nil && err != goredis.Nil {
				// Not the defaults: saved back, they would lift the kill switch.
				http.Error(w, "Failed to read the stored configuration", http.StatusInternalServerError)
				return
			}
			if err != nil {
				// Return default configuration if not found
				defaultConfig := TradingConfig{
					LiveOrders:       false,
					Quantity:         1,
					TargetProfitPct:  1.5,
					HardSLPct:        20.0,
					TrailSLPct:       10.0,
					TrailStartPct:    5.0,
					KillSwitch:       false,
					MaxDailyLoss:     10000,
					SkipFirstMinutes: 15,
					SkipLastMinutes:  30,
				}
				json.NewEncoder(w).Encode(defaultConfig)
				return
			}

			var config TradingConfig
			if err := json.Unmarshal([]byte(val), &config); err != nil {
				http.Error(w, "Failed to parse configuration", http.StatusInternalServerError)
				return
			}

			json.NewEncoder(w).Encode(config)
			return
		}

		if r.Method == "POST" {
			var config TradingConfig
			if err := json.NewDecoder(r.Body).Decode(&config); err != nil {
				http.Error(w, "Invalid JSON", http.StatusBadRequest)
				return
			}

			// Validate configuration
			if config.Quantity < 1 || config.Quantity > 10 {
				http.Error(w, "Quantity must be between 1 and 10", http.StatusBadRequest)
				return
			}
			if config.TargetProfitPct < 0.5 || config.TargetProfitPct > 10 {
				http.Error(w, "Target profit must be between 0.5% and 10%", http.StatusBadRequest)
				return
			}
			if config.HardSLPct < 5 || config.HardSLPct > 50 {
				http.Error(w, "Hard SL must be between 5% and 50%", http.StatusBadRequest)
				return
			}

			if config.Lots == nil {
				stored, err := rdb.Get(ctx, model.TradingConfigKey).Bytes()
				if err != nil && err != goredis.Nil {
					http.Error(w, "Failed to read the stored configuration", http.StatusInternalServerError)
					return
				}
				config.keepStoredLots(stored)
			} else {
				snap, _ := rdb.Get(ctx, metrics.SnapshotKeyStratEngine).Bytes()
				if err := checkTradingLots(config.Lots, snap); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
			}

			// Save configuration to Redis
			configJSON, err := json.Marshal(config)
			if err != nil {
				http.Error(w, "Failed to serialize configuration", http.StatusInternalServerError)
				return
			}

			if err := rdb.Set(ctx, model.TradingConfigKey, configJSON, 0).Err(); err != nil {
				http.Error(w, "Failed to save configuration", http.StatusInternalServerError)
				return
			}

			// Keep a copy in MEGA: Redis can be lost, the setting must not be.
			saveTradingBackup(backup, configJSON)

			// Publish configuration update to strategy engine
			if err := rdb.Publish(ctx, model.TradingConfigChannel, string(configJSON)).Err(); err != nil {
				log.Printf("[api_gateway] Failed to publish config update: %v", err)
			}

			log.Printf("[api_gateway] Trading configuration updated: kill switch=%v, real orders=%v, lots=%v",
				config.KillSwitch, config.RealOrders, config.Lots)

			json.NewEncoder(w).Encode(map[string]interface{}{
				"success": true,
				"message": "Configuration saved successfully",
			})
			return
		}

		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// makeAllSessionsHealthHandler creates HTTP handler for comprehensive session health
// Checks both API Gateway session and StratEngine session (via Redis)
func makeAllSessionsHealthHandler(rdb *goredis.Client, ctx context.Context, accountSvc *AccountService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}

		response := map[string]interface{}{
			"timestamp": time.Now().UTC().Format(time.RFC3339),
			"sessions":  make(map[string]interface{}),
		}

		// 1. API Gateway Session Health
		if accountSvc != nil && accountSvc.sessionManager != nil {
			sessionInfo := accountSvc.sessionManager.GetSessionInfo()
			response["sessions"].(map[string]interface{})["api_gateway"] = map[string]interface{}{
				"service":              "api_gateway",
				"purpose":              "Balance, Orders, Profile",
				"healthy":              accountSvc.sessionManager.IsHealthy(),
				"valid":                sessionInfo["valid"],
				"age_minutes":          sessionInfo["age_minutes"],
				"time_until_refresh":   sessionInfo["time_until_refresh"],
				"circuit_breaker_open": sessionInfo["circuit_breaker_open"],
				"total_refreshes":      sessionInfo["total_refreshes"],
				"successful_refreshes": sessionInfo["successful_refreshes"],
				"failed_refreshes":     sessionInfo["failed_refreshes"],
				"last_refresh":         sessionInfo["last_refresh"],
				"last_error":           sessionInfo["last_error"],
				"last_error_kind":      sessionInfo["last_error_kind"],
				"failing_since":        sessionInfo["failing_since"],
			}
		} else {
			response["sessions"].(map[string]interface{})["api_gateway"] = map[string]interface{}{
				"service": "api_gateway",
				"purpose": "Balance, Orders, Profile",
				"status":  "not_configured",
				"message": "Angel One credentials not configured",
			}
		}

		// 2. StratEngine Session Health (via Redis snapshot)
		// StratEngine publishes its session health to Redis
		stratSessionKey := "session:stratengine:health"
		if val, err := rdb.Get(ctx, stratSessionKey).Result(); err == nil {
			var stratSession map[string]interface{}
			if json.Unmarshal([]byte(val), &stratSession) == nil {
				response["sessions"].(map[string]interface{})["stratengine"] = stratSession
			} else {
				response["sessions"].(map[string]interface{})["stratengine"] = map[string]interface{}{
					"service": "stratengine",
					"purpose": "Order Execution",
					"status":  "unknown",
					"message": "Failed to parse session health data",
				}
			}
		} else {
			response["sessions"].(map[string]interface{})["stratengine"] = map[string]interface{}{
				"service": "stratengine",
				"purpose": "Order Execution",
				"status":  "unknown",
				"message": "Session health data not available (service may not be running)",
			}
		}

		// 3. Overall Health Status
		response["overall"] = overallSessionHealth(response["sessions"].(map[string]interface{}))

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
	}
}

// overallSessionHealth sums the sessions. A session in status "paper" (no
// broker session on purpose) counts as neither healthy nor unhealthy.
func overallSessionHealth(sessions map[string]interface{}) map[string]interface{} {
	allHealthy := true
	sessionCount := 0
	healthyCount := 0
	for _, sessionData := range sessions {
		sessionMap, ok := sessionData.(map[string]interface{})
		if !ok {
			sessionCount++
			continue
		}
		if s, _ := sessionMap["status"].(string); s == "paper" {
			continue
		}
		sessionCount++
		if healthy, exists := sessionMap["healthy"]; exists {
			if h, ok := healthy.(bool); ok && h {
				healthyCount++
			} else {
				allHealthy = false
			}
		} else if s, ok := sessionMap["status"].(string); ok && s != "healthy" {
			allHealthy = false
		}
	}
	return map[string]interface{}{
		"all_healthy":      allHealthy,
		"total_sessions":   sessionCount,
		"healthy_sessions": healthyCount,
	}
}
