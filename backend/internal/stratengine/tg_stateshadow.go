package stratengine

import (
	"context"
	"log"
	"sync"
	"time"

	"trading-systemv1/internal/model"
	redisstore "trading-systemv1/internal/store/redis"
	"trading-systemv1/internal/strategy"
	"trading-systemv1/internal/tgcall"
)

// The shared call state (internal/tgcall) in shadow: it follows every
// outcome stratengine reports, and tgStateLoop compares it with what the
// strategies hold. Differences are logged and kept for the dashboard;
// nothing trades on them.

const (
	tgStateEvery = 10 * time.Second
	tgStateKept  = 24 * time.Hour // after a call's last event
)

type tgStateShadow struct {
	mu     sync.Mutex
	calls  map[string]*tgShadowCall
	report func(model.TGStateDiff) // nil = not reported
}

type tgShadowCall struct {
	st       tgcall.State
	event    string // last state event
	at       time.Time
	seen     string // difference of the last pass
	reported string
}

// apply follows one outcome. It may run under a strategy's lock, so it
// must never call into one.
func (s *tgStateShadow) apply(call, event string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.calls[call]
	if c == nil {
		c = &tgShadowCall{}
	}
	if c.st.Apply(tgcall.Event{Name: event, At: at}) == tgcall.Note {
		return
	}
	c.event, c.at = event, at
	if s.calls == nil {
		s.calls = make(map[string]*tgShadowCall)
	}
	s.calls[call] = c
}

// tgCallPhase is where tg says its calls are.
func tgCallPhases(tg *strategy.TelegramSignal) map[string]string {
	out := make(map[string]string)
	for _, a := range tg.Arms() {
		if a.Active {
			out[a.Call.Key()] = string(tgcall.Confirmed)
		} else {
			out[a.Call.Key()] = string(tgcall.Waiting)
		}
	}
	if p := tg.Position(); p != nil {
		out[p.Arm.Call.Key()] = "in trade"
	}
	return out
}

func phaseText(s *tgcall.State) string {
	if s.InTrade() {
		return "in trade" // a strategy without an entry cap knows no fill
	}
	return string(s.Phase)
}

// seedTGStates takes over the calls tg restored: they sent no event in
// this run.
func (svc *Service) seedTGStates(tg *strategy.TelegramSignal) {
	now := time.Now()
	for call, phase := range tgCallPhases(tg) {
		svc.tgStates.mu.Lock()
		_, known := svc.tgStates.calls[call]
		svc.tgStates.mu.Unlock()
		if known {
			continue
		}
		svc.tgStates.apply(call, tgcall.Armed, now)
		switch phase {
		case string(tgcall.Confirmed):
			svc.tgStates.apply(call, tgcall.Active, now)
		case "in trade":
			svc.tgStates.apply(call, tgcall.Entered, now)
		}
	}
}

func (svc *Service) tgStateLoop(ctx context.Context) {
	svc.tgStates.mu.Lock()
	svc.tgStates.report = svc.sendTGStateDiff
	svc.tgStates.mu.Unlock()
	t := time.NewTicker(tgStateEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			svc.checkTGStates(time.Now())
		}
	}
}

// checkTGStates compares every call once. A difference counts when two
// passes in a row see it, since a call may move between the two reads.
func (svc *Service) checkTGStates(now time.Time) {
	have := make(map[string]string)
	for _, tg := range svc.tgAll() {
		for call, phase := range tgCallPhases(tg) {
			have[call] = phase
		}
	}
	s := &svc.tgStates
	s.mu.Lock()
	defer s.mu.Unlock()
	for call := range have {
		if s.calls[call] == nil {
			if s.calls == nil {
				s.calls = make(map[string]*tgShadowCall)
			}
			s.calls[call] = &tgShadowCall{at: now, event: "no event"}
		}
	}
	for call, c := range s.calls {
		h, held := have[call]
		want, diff := phaseText(&c.st), ""
		switch {
		case held && h != want:
			diff = h
		case !held && c.st.Open() && c.st.Phase != tgcall.OnHold && c.st.Phase != tgcall.None:
			diff = "gone"
		}
		if diff == "" {
			c.seen = ""
			if !held && now.Sub(c.at) > tgStateKept {
				delete(s.calls, call)
			}
			continue
		}
		key := diff + "/" + want
		if c.seen == key && c.reported != key {
			c.reported = key
			if want == "" {
				want = "unknown"
			}
			if s.report != nil {
				s.report(model.TGStateDiff{TS: now, Service: "stratengine", Call: call, Have: diff, Want: want, Event: c.event})
			}
		}
		c.seen = key
	}
}

// sendTGStateDiff logs d and keeps it for the dashboard. It does not block.
func (svc *Service) sendTGStateDiff(d model.TGStateDiff) {
	log.Printf("[stratengine] call state differs %s: strategy says %s, its events say %s (after %s)", d.Call, d.Have, d.Want, d.Event)
	if svc.redisWriter != nil {
		go redisstore.PushTGStateDiff(svc.redisWriter.Client(), d)
	}
}
