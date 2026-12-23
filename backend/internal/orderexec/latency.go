package orderexec

import (
	"log"
	"sync"
	"time"

	"trading-systemv1/internal/metrics"
)

// ObserveStage records how long one stage of the signal → broker order
// path took (Prometheus orderpath_stage_ms). Safe without metrics.
func (oe *OrderExecutor) ObserveStage(stage string, d time.Duration) {
	if oe.prom == nil || oe.prom.OrderStageMs == nil {
		return
	}
	oe.prom.OrderStageMs.WithLabelValues(stage).Observe(float64(d.Microseconds()) / 1000)
}

// stageTimes is one real order's pre-send and send timings.
type stageTimes struct {
	toExecutor, journal, persist, placeAck time.Duration
	failed                                 bool      // the broker refused the order or the call failed
	triggerAt                              time.Time // Signal.TriggerAt: the Telegram post's receive time
	triggerLagMS                           int64
	recvToExec                             time.Duration
}

// ackKeep is how many recent send→ack samples the dashboard shows.
const ackKeep = 20

// ackRing keeps the last ackKeep real orders' send→ack times in memory
// (lost on restart; the Prometheus histogram has the long view).
type ackRing struct {
	mu      sync.Mutex
	samples []metrics.PlaceAckSample // oldest first
}

func (r *ackRing) add(s metrics.PlaceAckSample) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples = append(r.samples, s)
	if len(r.samples) > ackKeep {
		r.samples = append([]metrics.PlaceAckSample(nil), r.samples[len(r.samples)-ackKeep:]...)
	}
}

// newestFirst returns a copy, newest first.
func (r *ackRing) newestFirst() []metrics.PlaceAckSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]metrics.PlaceAckSample, len(r.samples))
	for i, s := range r.samples {
		out[len(r.samples)-1-i] = s
	}
	return out
}

// PlaceAckSnapshot is how long Angel took to answer the last real orders,
// for the dashboard. No samples in paper mode.
func (oe *OrderExecutor) PlaceAckSnapshot() *metrics.PlaceAckSnapshot {
	return metrics.SummarizePlaceAcks(oe.acks.newestFirst())
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// logStages logs and records one real order's timings.
func (oe *OrderExecutor) logStages(direction, strategy, symbol string, st stageTimes) {
	if st.toExecutor > 0 {
		oe.ObserveStage("signal_to_executor", st.toExecutor)
	}
	if direction == "BUY" {
		oe.ObserveStage("journal", st.journal)
		oe.ObserveStage("persist", st.persist)
	}
	oe.ObserveStage("place_ack", st.placeAck)
	sample := metrics.PlaceAckSample{At: time.Now().Format(time.RFC3339), Direction: direction, Symbol: symbol, MS: ms(st.placeAck), OK: !st.failed}
	if !st.triggerAt.IsZero() {
		sample.TGLagMS = st.triggerLagMS
		sample.RecvToExecMS = ms(st.recvToExec)
		sample.JournalMS, sample.PersistMS = ms(st.journal), ms(st.persist)
		sample.TotalMS = ms(time.Since(st.triggerAt))
	}
	oe.acks.add(sample)
	log.Printf("%s ⏱ %s %s %s: signal→executor %.1fms | journal %.1fms | persist %.1fms | send→ack %.1fms",
		oe.logPrefix(), direction, strategy, symbol, ms(st.toExecutor), ms(st.journal), ms(st.persist), ms(st.placeAck))
}
