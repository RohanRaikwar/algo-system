package metrics

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"time"

	goredis "github.com/go-redis/redis/v8"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"trading-systemv1/internal/model"
)

// Each process keeps its own Prometheus registry, so the gateway cannot read
// mdengine's or stratengine's counters from memory. Instead each process
// writes a small JSON snapshot to Redis on an interval, with a TTL a few
// intervals long: a missing key means the process is not reporting.
const (
	SnapshotKeyMDEngine    = "metrics:snapshot:mdengine"
	SnapshotKeyIndEngine   = "metrics:snapshot:indengine"
	SnapshotKeyStratEngine = "metrics:snapshot:stratengine"
)

// PipelineSnapshot is mdengine's market-data pipeline state.
type PipelineSnapshot struct {
	TicksTotal           float64 `json:"ticks_total"`
	CandlesTotal         float64 `json:"candles_total"`
	DroppedTicks         float64 `json:"dropped_ticks"`
	LateTicks            float64 `json:"late_ticks"`
	StaleCandlesRejected float64 `json:"stale_candles_rejected"`
	WSReconnects         float64 `json:"ws_reconnects"`
	FeedSeqGaps          float64 `json:"feed_seq_gaps"`
	FeedStaleAlerts      float64 `json:"feed_stale_alerts"`
	FeedConnsUp          float64 `json:"feed_conns_up"`
	FeedConnsWanted      float64 `json:"feed_conns_wanted"`
	CandleLagSec         float64 `json:"candle_lag_sec"`
	WatermarkDelaySec    float64 `json:"watermark_delay_sec"`
	MarketOpen           bool    `json:"market_open"`
	UpdatedAt            string  `json:"updated_at"`
}

// IndicatorSnapshot is indengine's state.
type IndicatorSnapshot struct {
	IndicatorsTotal float64 `json:"indicators_total"`
	UpdatedAt       string  `json:"updated_at"`
}

// OrderSnapshot is stratengine's order-path guard state.
type OrderSnapshot struct {
	CBState    float64 `json:"cb_state"`    // 0=closed, 1=open, 2=half-open
	CBFailures float64 `json:"cb_failures"` // consecutive failures
	RLCount    float64 `json:"rl_count"`    // orders in the current window
	RLMax      float64 `json:"rl_max"`      // allowed orders per window
	// OrderWS is the broker order-status socket. Nil from an older build.
	OrderWS *OrderWSSnapshot `json:"order_ws,omitempty"`
	// PlaceAck is how long Angel took to answer recent real orders
	// (send→ack). Nil from an older build; empty Recent in paper mode.
	PlaceAck *PlaceAckSnapshot `json:"place_ack,omitempty"`
	// LiveArmed: an Angel order session is attached (real orders possible).
	// RealOn: armed and the dashboard Real orders switch is on. Arming: the
	// login is in progress. ArmError: why arming failed. CanArm: the server
	// holds Angel credentials.
	LiveArmed bool   `json:"live_armed"`
	RealOn    bool   `json:"real_on"`
	Arming    bool   `json:"arming,omitempty"`
	ArmError  string `json:"arm_error,omitempty"`
	CanArm    bool   `json:"can_arm"`
	// Lots is the lots per trade of every index, with its lot size.
	Lots []model.LotSetting `json:"lots,omitempty"`
	// ServerIP is the address stratengine's orders leave from.
	ServerIP  *ServerIPSnapshot `json:"server_ip,omitempty"`
	UpdatedAt string            `json:"updated_at"`
}

// ServerIPSnapshot is the server's outgoing public IP, which must be the
// one registered with Angel for API orders.
type ServerIPSnapshot struct {
	IP         string `json:"ip"`                   // "" until the first lookup worked
	Registered string `json:"registered,omitempty"` // ANGEL_CLIENT_PUBLIC_IP
	Previous   string `json:"previous,omitempty"`   // the address before the last change
	ChangedAt  string `json:"changed_at,omitempty"` // RFC3339
	CheckedAt  string `json:"checked_at,omitempty"` // RFC3339, last good lookup
	Error      string `json:"error,omitempty"`      // why the last lookup failed
	// Test is the last dashboard test of the address with Angel.
	Test *ServerIPTest `json:"test,omitempty"`
}

// Results of a ServerIPTest.
const (
	IPAccepted = "accepted" // Angel took an order request from the address
	IPRefused  = "refused"  // Angel named the address as the reason
	IPUnclear  = "unclear"  // anything else
)

// ServerIPTest is Angel's answer to a cancel of an order that does not
// exist, sent to learn whether it takes order requests from this address.
type ServerIPTest struct {
	Result  string `json:"result"`
	Message string `json:"message"` // Angel's words, or why there are none
	IP      string `json:"ip"`      // the address tested
	At      string `json:"at"`      // RFC3339
	// MS is send → answer of the cancel on an open connection, the route and
	// client of real orders; 0 when Angel gave no answer.
	MS float64 `json:"ms,omitempty"`
}

// Matches reports whether the address is the registered one.
func (s ServerIPSnapshot) Matches() bool { return s.IP != "" && s.IP == s.Registered }

// PlaceAckSample is one real order's send→ack time.
type PlaceAckSample struct {
	At        string  `json:"at"` // RFC3339
	Direction string  `json:"direction"`
	Symbol    string  `json:"symbol"`
	MS        float64 `json:"ms"`
	OK        bool    `json:"ok"` // false: the broker refused or the call failed
	// Stages before the send, from the Telegram post that triggered the
	// order (0 = unknown). TGLagMS is Telegram send → our receive (1 s
	// resolution); RecvToExecMS is our receive → executor start; TotalMS is
	// our receive → Angel ack.
	TGLagMS      int64   `json:"tg_lag_ms,omitempty"`
	RecvToExecMS float64 `json:"recv_to_exec_ms,omitempty"`
	JournalMS    float64 `json:"journal_ms,omitempty"`
	PersistMS    float64 `json:"persist_ms,omitempty"`
	TotalMS      float64 `json:"total_ms,omitempty"`
}

// PlaceAckSnapshot summarises the last real orders' send→ack times.
type PlaceAckSnapshot struct {
	Count  int     `json:"count"` // samples in Recent that were accepted
	LastMS float64 `json:"last_ms"`
	AvgMS  float64 `json:"avg_ms"`
	P95MS  float64 `json:"p95_ms"`
	MaxMS  float64 `json:"max_ms"`
	// AvgTotalMS averages TotalMS over accepted rows that have one.
	AvgTotalMS float64          `json:"avg_total_ms,omitempty"`
	Recent     []PlaceAckSample `json:"recent"` // newest first
}

// SummarizePlaceAcks builds the snapshot from samples, newest first. Failed
// orders are listed but do not count toward the averages.
func SummarizePlaceAcks(recent []PlaceAckSample) *PlaceAckSnapshot {
	s := &PlaceAckSnapshot{Recent: recent}
	var ok []float64
	var totalSum float64
	var totals int
	for _, r := range recent {
		if r.OK {
			ok = append(ok, r.MS)
			if r.TotalMS > 0 {
				totalSum += r.TotalMS
				totals++
			}
		}
	}
	if totals > 0 {
		s.AvgTotalMS = totalSum / float64(totals)
	}
	s.Count = len(ok)
	if len(ok) == 0 {
		return s
	}
	for _, r := range recent {
		if r.OK {
			s.LastMS = r.MS
			break
		}
	}
	sorted := append([]float64(nil), ok...)
	sort.Float64s(sorted)
	sum := 0.0
	for _, v := range sorted {
		sum += v
	}
	s.AvgMS, s.MaxMS = sum/float64(len(sorted)), sorted[len(sorted)-1]
	s.P95MS = sorted[(len(sorted)*95+99)/100-1]
	return s
}

// OrderWSSnapshot is the state of Angel One's order-status socket.
type OrderWSSnapshot struct {
	Status     string  `json:"status"`       // off | paper | connecting | up | down
	Since      string  `json:"since"`        // last status change, RFC3339; empty if never set
	Reconnects float64 `json:"reconnects"`   // connects after the first
	Pushes     float64 `json:"pushes"`       // order updates received
	LastPushAt string  `json:"last_push_at"` // empty if none yet
	LastError  string  `json:"last_error"`   // error that ended the last failed session
}

// Value reads the current value of a Counter or Gauge. It returns 0 for a nil
// collector or one that yields no sample.
func Value(col prometheus.Collector) float64 {
	if col == nil {
		return 0
	}
	ch := make(chan prometheus.Metric, 1)
	col.Collect(ch)
	select {
	case m := <-ch:
		var d dto.Metric
		if err := m.Write(&d); err != nil {
			return 0
		}
		if d.Counter != nil {
			return d.Counter.GetValue()
		}
		if d.Gauge != nil {
			return d.Gauge.GetValue()
		}
	default:
	}
	return 0
}

// PipelineSnapshot reads mdengine's counters. The caller fills
// WatermarkDelaySec, which lives on the aggregator rather than a gauge.
func (m *Metrics) PipelineSnapshot() PipelineSnapshot {
	return PipelineSnapshot{
		TicksTotal:           Value(m.TicksTotal),
		CandlesTotal:         Value(m.CandlesTotal),
		DroppedTicks:         Value(m.DroppedTicks),
		LateTicks:            Value(m.LateTicks),
		StaleCandlesRejected: Value(m.StaleCandlesRejected),
		WSReconnects:         Value(m.WSReconnects),
		FeedSeqGaps:          Value(m.FeedSeqGaps),
		FeedStaleAlerts:      Value(m.FeedStaleAlerts),
		FeedConnsUp:          Value(m.FeedConnsUp),
		FeedConnsWanted:      Value(m.FeedConnsWanted),
		CandleLagSec:         Value(m.CandleLag),
		MarketOpen:           Value(m.MarketState) == 1,
	}
}

// IndicatorSnapshot reads indengine's counters.
func (m *Metrics) IndicatorSnapshot() IndicatorSnapshot {
	return IndicatorSnapshot{IndicatorsTotal: Value(m.IndicatorsTotal)}
}

// OrderSnapshot reads the order executor's breaker and limiter gauges.
func (m *Metrics) OrderSnapshot() OrderSnapshot {
	return OrderSnapshot{
		CBState:    Value(m.OrderCBState),
		CBFailures: Value(m.OrderCBFailures),
		RLCount:    Value(m.OrderRLCount),
		RLMax:      Value(m.OrderRLMax),
	}
}

// SnapshotTTL is how long a published snapshot stays readable.
func SnapshotTTL(interval time.Duration) time.Duration { return 3*interval + time.Second }

// RunSnapshotPublisher writes build() as JSON to key every interval until ctx
// is done. Off the hot path: it only reads counters. Write errors are logged
// once per failure streak and never stop the loop.
func RunSnapshotPublisher(ctx context.Context, rdb *goredis.Client, key string, interval time.Duration, build func() any) {
	if rdb == nil {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		data, err := json.Marshal(build())
		if err != nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, time.Second)
		err = rdb.Set(cctx, key, data, SnapshotTTL(interval)).Err()
		cancel()
		if err != nil && !failing {
			log.Printf("[metrics] snapshot %s write failed: %v", key, err)
		}
		failing = err != nil
	}
}

// Stamp returns the current time in the snapshot UpdatedAt format.
func Stamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }
