package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// telegramView is /api/telegram: the tgsignal service's health and the
// latest messages it read, newest first, each with what stratengine did.
// Groups sums up each followed group's trade history (model.TGHistoryDays)
// so the group list is right even when its calls left the recent list.
// With ?chat=<id>, Messages is that group's history merged with its
// recent messages, and Groups is empty.
type telegramView struct {
	Running  bool                       `json:"running"` // status key present (tgsignal alive)
	Status   *model.TGStatus            `json:"status"`
	Messages []model.TGMessageView      `json:"messages"`
	Groups   map[string]telegramSummary `json:"groups,omitempty"`
}

// telegramSummary is one group's trade history in short.
type telegramSummary struct {
	Trades      int                  `json:"trades"`       // calls in the history
	TradesToday int                  `json:"trades_today"` // of them sent today (IST)
	Last        *model.TGMessageView `json:"last,omitempty"`
}

func makeTelegramHandler(rdb *goredis.Client, ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var v telegramView
		if c := r.URL.Query().Get("chat"); c != "" {
			chat, err := strconv.ParseInt(c, 10, 64)
			if err != nil {
				http.Error(w, `{"error":"bad chat"}`, http.StatusBadRequest)
				return
			}
			v = loadTelegramChat(rctx, rdb, chat, time.Now())
		} else {
			v = loadTelegramView(rctx, rdb, time.Now())
		}
		_ = json.NewEncoder(w).Encode(v)
	}
}

func loadTelegramView(ctx context.Context, rdb *goredis.Client, now time.Time) telegramView {
	v := telegramView{Messages: []model.TGMessageView{}}
	loadTelegramStatus(ctx, rdb, &v)
	raws, _ := rdb.LRange(ctx, model.TGMessagesKey, 0, -1).Result()
	outcomes, _ := rdb.HGetAll(ctx, model.TGOutcomesKey).Result()
	timelines, _ := rdb.HGetAll(ctx, model.TGTimelineKey).Result()
	v.Messages = decodeTGMessages(raws, outcomes, timelines)
	if v.Status != nil {
		v.Groups = map[string]telegramSummary{}
		for _, chat := range v.Status.Telegram.Chats {
			hist, _ := rdb.LRange(ctx, model.TGChatMessagesKey(chat), 0, -1).Result()
			if len(hist) == 0 {
				continue
			}
			v.Groups[strconv.FormatInt(chat, 10)] = summarizeTG(decodeTGMessages(hist, outcomes, timelines), now)
		}
	}
	return v
}

// loadTelegramChat is one group's history: its trade-message list merged
// with its messages in the recent list, newest first, at most
// model.TGHistoryDays old.
func loadTelegramChat(ctx context.Context, rdb *goredis.Client, chat int64, now time.Time) telegramView {
	v := telegramView{Messages: []model.TGMessageView{}}
	loadTelegramStatus(ctx, rdb, &v)
	hist, _ := rdb.LRange(ctx, model.TGChatMessagesKey(chat), 0, -1).Result()
	recent, _ := rdb.LRange(ctx, model.TGMessagesKey, 0, -1).Result()
	outcomes, _ := rdb.HGetAll(ctx, model.TGOutcomesKey).Result()
	timelines, _ := rdb.HGetAll(ctx, model.TGTimelineKey).Result()
	seen := make(map[string]bool, len(hist))
	var raws []string
	for _, r := range append(hist, recent...) {
		if !seen[r] { // the same reading is in both lists byte for byte
			seen[r] = true
			raws = append(raws, r)
		}
	}
	since := now.Add(-model.TGHistoryDays * 24 * time.Hour)
	for _, m := range decodeTGMessages(raws, outcomes, timelines) {
		if m.ChatID == chat && !m.SentAt.Before(since) {
			v.Messages = append(v.Messages, m)
		}
	}
	sort.SliceStable(v.Messages, func(i, j int) bool { return tgArrived(v.Messages[i]).After(tgArrived(v.Messages[j])) })
	return v
}

func loadTelegramStatus(ctx context.Context, rdb *goredis.Client, v *telegramView) {
	if raw, err := rdb.Get(ctx, model.TGStatusKey).Result(); err == nil {
		var st model.TGStatus
		if json.Unmarshal([]byte(raw), &st) == nil {
			v.Running, v.Status = true, &st
		}
	}
}

// decodeTGMessages parses message rows and attaches each call's outcome
// and timeline.
func decodeTGMessages(raws []string, outcomes, timelines map[string]string) []model.TGMessageView {
	out := make([]model.TGMessageView, 0, len(raws))
	for _, raw := range raws {
		var m model.TGMessageView
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		m.Outcome = outcomes[m.Key()]
		if raw := timelines[m.Key()]; raw != "" {
			_ = json.Unmarshal([]byte(raw), &m.Timeline)
		}
		out = append(out, m)
	}
	return out
}

// tgArrived is when a message reached tgsignal (its send time if unknown).
func tgArrived(m model.TGMessageView) time.Time {
	if !m.ReceivedAt.IsZero() {
		return m.ReceivedAt
	}
	return m.SentAt
}

var tgIST = time.FixedZone("IST", 5*3600+1800)

// summarizeTG counts a group's calls (one per message, edits included)
// in its history, today's among them, and its newest message.
func summarizeTG(ms []model.TGMessageView, now time.Time) telegramSummary {
	var s telegramSummary
	today := now.In(tgIST).Format("2006-01-02")
	calls := map[string]bool{}
	for i := range ms {
		m := ms[i]
		if s.Last == nil || tgArrived(m).After(tgArrived(*s.Last)) {
			s.Last = &ms[i]
		}
		if m.Verdict != "SENT" || calls[m.Key()] {
			continue
		}
		calls[m.Key()] = true
		s.Trades++
		if m.SentAt.In(tgIST).Format("2006-01-02") == today {
			s.TradesToday++
		}
	}
	return s
}
