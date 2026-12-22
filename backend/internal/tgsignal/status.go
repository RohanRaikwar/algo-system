package tgsignal

import (
	"strconv"
	"sync"
	"time"

	"trading-systemv1/internal/model"
)

// statusTracker keeps the service's health for the dashboard. Daily
// counters reset at local midnight.
type statusTracker struct {
	mu    sync.Mutex
	st    model.TGStatus
	day   string
	sched *llmScheduler // nil = no LLM queue to show
	// remote is the llmreader service, nil = not used.
	remote *llmRemote
	// llmOn says whether messages go to the LLM now.
	llmOn func() bool
	// poller is the channel poller, nil until it runs.
	poller *channelPoller
	// img is the image read, nil when off.
	img *imageTools
	// learn is the lexicon learner, nil when off.
	learn *learner
}

func newStatusTracker(cfg Config) *statusTracker {
	t := &statusTracker{}
	t.st.Telegram.Chats = append([]int64(nil), cfg.ChatIDs...)
	t.st.Verdicts = map[string]int{}
	return t
}

// rollDay resets daily counters on a new day. The caller holds t.mu.
func (t *statusTracker) rollDay(now time.Time) {
	if d := now.Format("2006-01-02"); d != t.day {
		t.day = d
		t.st.Verdicts = map[string]int{}
		t.st.Reads = nil
		t.st.Outcomes = nil
		t.st.LLM.ReadsToday, t.st.LLM.ErrorsToday, t.st.LLM.TokensToday, t.st.LLM.AvgTokens = 0, 0, 0, 0
	}
}

// setChats replaces the followed chats (dashboard edit).
func (t *statusTracker) setChats(ids []int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.st.Telegram.Chats = append([]int64(nil), ids...)
}

// setTitles stores the followed chats' names (from the dialog scan).
func (t *statusTracker) setTitles(titles map[int64]string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.st.Telegram.ChatTitles == nil {
		t.st.Telegram.ChatTitles = map[string]string{}
	}
	for id, title := range titles {
		t.st.Telegram.ChatTitles[strconv.FormatInt(id, 10)] = title
	}
}

func (t *statusTracker) telegramUp(user string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.st.Telegram.Connected, t.st.Telegram.User, t.st.Telegram.Since, t.st.Telegram.LastError = true, user, now, ""
}

func (t *statusTracker) telegramDown(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.st.Telegram.Connected = false
	if err != nil {
		t.st.Telegram.LastError = err.Error()
	}
}

// polled notes that Telegram answered a channel poll.
func (t *statusTracker) polled(now time.Time) {
	t.mu.Lock()
	t.st.Telegram.LastPollAt = now
	t.mu.Unlock()
}

func (t *statusTracker) message(now time.Time) {
	t.mu.Lock()
	t.st.Telegram.LastMessageAt = now
	t.mu.Unlock()
}

func (t *statusTracker) verdict(v string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollDay(now)
	t.st.Verdicts[v]++
}

// outcome counts one stratengine outcome that took lag to reach us.
func (t *statusTracker) outcome(lag time.Duration, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollDay(now)
	if t.st.Outcomes == nil {
		t.st.Outcomes = &model.TGOutcomeLag{}
	}
	o := t.st.Outcomes
	o.Count++
	o.LastLagMS = max(lag.Milliseconds(), 0)
	o.MaxLagMS = max(o.MaxLagMS, o.LastLagMS)
}

// stateDiffs keeps today's disagreements with the shared call state, read
// from the list both services write (newest last).
func (t *statusTracker) stateDiffs(ds []model.TGStateDiff, now time.Time) {
	n, last := 0, (*model.TGStateDiff)(nil)
	for i := range ds {
		if ds[i].TS.In(now.Location()).Format("2006-01-02") == now.Format("2006-01-02") {
			n, last = n+1, &ds[i]
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.st.StateDiffs, t.st.StateDiffLast = n, last
}

// reading counts one published reading of chat: by code, or only by the
// LLM (a miss).
func (t *statusTracker) reading(chat int64, miss bool, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollDay(now)
	if t.st.Reads == nil {
		t.st.Reads = map[string]model.TGReadCount{}
	}
	k := strconv.FormatInt(chat, 10)
	c := t.st.Reads[k]
	if miss {
		c.LLM++
	} else {
		c.Code++
	}
	t.st.Reads[k] = c
}

func (t *statusTracker) llmRead(tokens int, err error, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollDay(now)
	t.st.LLM.LastReadAt = now
	if err != nil {
		t.st.LLM.OK, t.st.LLM.LastError = false, err.Error()
		t.st.LLM.ErrorsToday++
		return
	}
	t.st.LLM.OK, t.st.LLM.LastError = true, ""
	t.st.LLM.ReadsToday++
	t.st.LLM.TokensToday += tokens
	t.st.LLM.AvgTokens = t.st.LLM.TokensToday / t.st.LLM.ReadsToday
}

// snapshot returns a copy for publishing.
func (t *statusTracker) snapshot(now time.Time) model.TGStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rollDay(now)
	s := t.st
	s.UpdatedAt = now
	s.LLM.Enabled = t.llmOn != nil && t.llmOn()
	if t.sched != nil {
		q := t.sched.stats()
		if t.remote != nil {
			s.LLM.Service = "down"
			if rq, ok := t.remote.queueStats(); ok {
				q, s.LLM.Service = rq, "up"
			}
		}
		s.LLM.Queue, s.LLM.Running, s.LLM.BudgetTokens, s.LLM.ProviderInUse = q.Queue, q.Running, q.Budget, q.Provider
		s.LLM.Providers, s.LLM.Health = q.Providers, q.Health
		s.LLM.Provider, s.LLM.Model = q.First, q.Models
	}
	if t.poller != nil {
		rps, hot, cold, floodAt, flood := t.poller.state()
		s.Telegram.PollRPS, s.Telegram.PollHotMS, s.Telegram.PollColdMS = rps, hot.Milliseconds(), cold.Milliseconds()
		s.Telegram.LastFloodAt, s.Telegram.LastFloodSec = floodAt, int(flood.Seconds())
	}
	if t.img != nil {
		st := t.img.stats(now)
		s.Images = &st
	}
	if t.learn != nil {
		st := t.learn.status()
		s.Learn = &st
	}
	s.Telegram.Chats = append([]int64(nil), t.st.Telegram.Chats...)
	if len(t.st.Telegram.ChatTitles) > 0 {
		s.Telegram.ChatTitles = make(map[string]string, len(t.st.Telegram.ChatTitles))
		for k, v := range t.st.Telegram.ChatTitles {
			s.Telegram.ChatTitles[k] = v
		}
	}
	if t.st.Outcomes != nil {
		o := *t.st.Outcomes
		s.Outcomes = &o
	}
	if len(t.st.Reads) > 0 {
		s.Reads = make(map[string]model.TGReadCount, len(t.st.Reads))
		for k, v := range t.st.Reads {
			s.Reads[k] = v
		}
	}
	s.Verdicts = make(map[string]int, len(t.st.Verdicts))
	for k, v := range t.st.Verdicts {
		s.Verdicts[k] = v
	}
	return s
}
