package tgsignal

import (
	"context"
	"encoding/json"
	"log"
	"strconv"
	"strings"
	"time"

	"trading-systemv1/internal/model"
	redisstore "trading-systemv1/internal/store/redis"
	"trading-systemv1/internal/tgcall"
)

// The shared call state (internal/tgcall) runs beside tradeCtx's own flags:
// it gets the same outcomes, and a difference is reported once
// (contexts.onDiff). Nothing here changes a context.

// shadow applies event to tc's shared state and compares. The caller holds
// cs.mu and has applied event to tc.
func (cs *contexts) shadow(tc *tradeCtx, event string, at time.Time) {
	if tc.sm.Apply(tgcall.Event{Name: event, At: at}) == tgcall.Note {
		return
	}
	have, want := tc.view(), viewOf(&tc.sm)
	if have == want {
		tc.smDiff = ""
		return
	}
	if d := have + "/" + want; d != tc.smDiff {
		tc.smDiff = d
		cs.diff(tc.call.Key(), have, want, event)
	}
}

func (cs *contexts) diff(call, have, want, event string) {
	if cs.onDiff != nil {
		cs.onDiff(model.TGStateDiff{TS: time.Now(), Service: "tgsignal", Call: call, Have: have, Want: want, Event: event})
	}
}

// view is tc's state as its own flags tell it, in the words of viewOf.
func (tc *tradeCtx) view() string {
	switch {
	case tc.closed:
		return "closed"
	case tc.filled:
		return confirmedText("held", tc.active)
	case tc.held:
		return confirmedText("buying", tc.active)
	case tc.active:
		return rebuyText("confirmed", tc.rebuy)
	}
	return rebuyText("waiting", tc.rebuy)
}

// viewOf is the shared state in the words of view. tradeCtx does not tell
// a parked or a just published call from a waiting one.
func viewOf(s *tgcall.State) string {
	switch s.Phase {
	case tgcall.Closed:
		return "closed"
	case tgcall.Held, tgcall.Buying:
		return confirmedText(string(s.Phase), s.Confirmed)
	case tgcall.Confirmed:
		return rebuyText("confirmed", s.Rebuy)
	}
	return rebuyText("waiting", s.Rebuy)
}

func confirmedText(s string, confirmed bool) string {
	if confirmed {
		return s + ", confirmed"
	}
	return s
}

func rebuyText(s string, rebuy bool) string {
	if rebuy {
		return s + " again"
	}
	return s
}

// replayState is the shared state after a journaled outcome column.
func replayState(outcome string, msgID int, sent time.Time, loc *time.Location) tgcall.State {
	var s tgcall.State
	for _, ev := range timedOutcome(outcome, msgID, sent, loc) {
		s.Apply(tgcall.Event{Name: ev.event, At: ev.at, ArmUntil: armWindow(ev)})
	}
	return s
}

// armWindow is the end of the arm window an ARMED or REPLACED detail gives.
func armWindow(ev timedEvent) time.Time {
	m := reArmWait.FindStringSubmatch(ev.detail)
	if m == nil {
		return time.Time{}
	}
	mins, _ := strconv.Atoi(m[1])
	return ev.at.Add(time.Duration(mins) * time.Minute)
}

// shadowReopen reports a journaled call that a restart reopens although its
// events say it is over, or the other way round.
func (cs *contexts) shadowReopen(c model.TGSignal, outcome string, sent time.Time) {
	s := replayState(outcome, c.MsgID, sent, time.Local)
	have, want := reopen(timedOutcome(outcome, c.MsgID, sent, time.Local)), s.Open() && s.Phase != tgcall.None
	switch {
	case have && !want:
		cs.diff(c.Key(), "reopened", viewOf(&s), "restart")
	case !have && want:
		cs.diff(c.Key(), "not reopened", string(s.Phase), "restart")
	}
}

// sendStateDiff logs d and keeps it for the dashboard. It does not block.
func (svc *Service) sendStateDiff(d model.TGStateDiff) {
	log.Printf("[tgsignal] call state differs %s: %s, shared state %s (after %s)", d.Call, d.Have, d.Want, d.Event)
	go redisstore.PushTGStateDiff(svc.rdb, d)
}

// readStateDiffs refreshes the status card's count of differences.
func (svc *Service) readStateDiffs(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := svc.rdb.LRange(ctx, model.TGStateDiffsKey, 0, -1).Result()
	if err != nil {
		return
	}
	ds := make([]model.TGStateDiff, 0, len(raw))
	for _, r := range raw {
		var d model.TGStateDiff
		if json.Unmarshal([]byte(r), &d) == nil {
			ds = append(ds, d)
		}
	}
	svc.status.stateDiffs(ds, time.Now())
}

// StateReplay is the shared state checked against a journal's calls.
type StateReplay struct {
	Calls int                 // calls with at least one outcome
	Diffs []model.TGStateDiff // where tradeCtx and the shared state differ
}

// ReplayStates runs every journaled call's outcomes through tradeCtx and
// the shared state machine (chat 0 = every chat).
func (j *Journal) ReplayStates(since time.Time, chat int64, defs Defaults, loc *time.Location) (StateReplay, error) {
	var rep StateReplay
	chats := []int64{chat}
	if chat == 0 {
		var err error
		if chats, err = j.chats(); err != nil {
			return rep, err
		}
	}
	for _, id := range chats {
		rows, err := j.since(id, since)
		if err != nil {
			return rep, err
		}
		seen := make(map[int]bool)
		for _, r := range rows {
			if r.verdict != VerdictSent || seen[r.msgID] || strings.TrimSpace(r.outcome) == "" {
				continue
			}
			c, ok := r.call(id, defs)
			if !ok {
				continue
			}
			seen[r.msgID] = true
			rep.Calls++
			cs := newContexts()
			var at time.Time
			cs.onDiff = func(d model.TGStateDiff) { d.TS = at; rep.Diffs = append(rep.Diffs, d) }
			cs.open(c, true, r.sent)
			for _, ev := range timedOutcome(r.outcome, r.msgID, r.sent, loc) {
				at = ev.at
				cs.outcomeDetail(c.Key(), ev.event, ev.detail, ev.at)
			}
			cs.shadowReopen(c, r.outcome, r.sent)
		}
	}
	return rep, nil
}
