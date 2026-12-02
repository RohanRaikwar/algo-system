package gateway

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

func tgRedis(t *testing.T) *goredis.Client {
	t.Helper()
	c := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:6379", DB: 15})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := c.Ping(ctx).Err(); err != nil {
		c.Close()
		t.Skipf("no local redis: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// A group's calls survive in its own list after the recent list moved
// on: the summary counts them and ?chat returns them with the recent ones.
func TestTelegramGroupHistory(t *testing.T) {
	c := tgRedis(t)
	ctx := context.Background()
	keys := []string{model.TGStatusKey, model.TGMessagesKey, model.TGOutcomesKey, model.TGTimelineKey, model.TGChatMessagesKey(7), model.TGChatMessagesKey(8)}
	c.Del(ctx, keys...)
	t.Cleanup(func() { c.Del(context.Background(), keys...) })

	now := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC) // 13:30 IST
	push := func(key string, m model.TGMessageView) {
		b, _ := json.Marshal(m)
		c.LPush(ctx, key, b)
	}
	st, _ := json.Marshal(model.TGStatus{Telegram: model.TGTelegramStatus{Chats: []int64{7, 8}}})
	c.Set(ctx, model.TGStatusKey, st, time.Minute)
	yesterday := model.TGMessageView{ChatID: 7, MsgID: 1, SentAt: now.Add(-24 * time.Hour), Text: "BUY NIFTY", Verdict: "SENT"}
	old := model.TGMessageView{ChatID: 7, MsgID: 2, SentAt: now.Add(-8 * 24 * time.Hour), Text: "BUY old", Verdict: "SENT"}
	today := model.TGMessageView{ChatID: 7, MsgID: 3, SentAt: now.Add(-time.Hour), Text: "BUY SENSEX", Verdict: "SENT"}
	reply := model.TGMessageView{ChatID: 7, MsgID: 4, SentAt: now.Add(-50 * time.Minute), Text: "Active", Verdict: "FOLLOW_UP", CallMsgID: 3}
	noise := model.TGMessageView{ChatID: 7, MsgID: 5, SentAt: now.Add(-time.Minute), Text: "join premium", Verdict: "NOISE"}
	for _, m := range []model.TGMessageView{old, yesterday, today, reply} {
		push(model.TGChatMessagesKey(7), m)
	}
	push(model.TGMessagesKey, reply) // still recent: in both lists
	push(model.TGMessagesKey, noise)
	c.HSet(ctx, model.TGOutcomesKey, "7:1", "ENTERED | EXIT")

	v := loadTelegramView(ctx, c, now)
	g := v.Groups["7"]
	if g.Trades != 3 || g.TradesToday != 1 || g.Last == nil || g.Last.MsgID != 4 {
		t.Fatalf("summary %+v", g)
	}
	if _, ok := v.Groups["8"]; ok {
		t.Fatal("empty group summarized")
	}

	h := loadTelegramChat(ctx, c, 7, now)
	var ids []int
	for _, m := range h.Messages {
		ids = append(ids, m.MsgID)
	}
	// Newest first, no duplicate of the reply, noise kept from the recent
	// list, the 8-day-old call dropped.
	want := []int{5, 4, 3, 1}
	if len(ids) != len(want) {
		t.Fatalf("history %v, want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("history %v, want %v", ids, want)
		}
	}
	if h.Messages[3].Outcome != "ENTERED | EXIT" {
		t.Fatalf("outcome %q", h.Messages[3].Outcome)
	}
}
