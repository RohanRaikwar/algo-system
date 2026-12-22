package tgsignal

import (
	"sync/atomic"
	"testing"

	"trading-systemv1/internal/model"
)

// A buy-on-price call names its contract before the LLM read ends; the call
// itself still waits for the read, and a disagreement publishes nothing.
func TestPrepareBeforeLLMRead(t *testing.T) {
	for _, agree := range []bool{true, false} {
		r := &scriptReader{gate: make(chan struct{}), res: func(text, reply string) (LLMResult, error) {
			if agree {
				return agreeing(text, reply)
			}
			return llmCall(22900, "CE", "50", "40"), nil
		}}
		h, s, j := newPipeline(t, r, true)
		h.chats.setPrice([]int64{42})
		var got atomic.Pointer[model.TGSignal]
		h.prepare = func(c model.TGSignal) { got.Store(&c) }
		h.r.dispatch(msg(1, realCall), tNow)
		waitFor(t, "prepare", func() bool { return got.Load() != nil })
		if c := got.Load(); c.Strike != 22750 || c.OptionType != "PE" || c.Key() != "42:1" || c.Validate() != nil {
			t.Fatalf("prepared %+v: %v", c, c.Validate())
		}
		if n, _ := s.counts(); n != 0 {
			t.Fatal("call sent before the LLM read")
		}
		close(r.gate)
		waitFor(t, "journal", func() bool {
			var n int
			_ = j.db.QueryRow(`SELECT count(*) FROM messages WHERE msg_id = 1`).Scan(&n)
			return n > 0
		})
		if n, _ := s.counts(); (n == 1) != agree {
			t.Fatalf("agree=%v: %d calls sent", agree, n)
		}
	}
}
