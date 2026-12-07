package tgsignal

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"

	"trading-systemv1/config"
	"trading-systemv1/internal/model"
)

// chatSet is the followed chats, swapped whole when the dashboard edits
// the list; reads (every message) take no lock.
type chatSet struct {
	p atomic.Pointer[map[int64]bool]
	// vision is the chats whose images are read (TGChannel.Vision).
	vision atomic.Pointer[map[int64]bool]
}

// isVision reports whether chat id posts its calls as images.
func (c *chatSet) isVision(id int64) bool {
	if m := c.vision.Load(); m != nil {
		return (*m)[id]
	}
	return false
}

func (c *chatSet) setVision(ids []int64) {
	m := make(map[int64]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	c.vision.Store(&m)
}

// visionIDs is the image chats, sorted.
func (c *chatSet) visionIDs() []int64 {
	m := c.vision.Load()
	if m == nil {
		return nil
	}
	out := make([]int64, 0, len(*m))
	for id, ok := range *m {
		if ok {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func newChatSet(ids []int64) *chatSet {
	c := &chatSet{}
	c.set(ids)
	return c
}

func (c *chatSet) has(id int64) bool {
	if m := c.p.Load(); m != nil {
		return (*m)[id]
	}
	return false
}

func (c *chatSet) set(ids []int64) {
	m := make(map[int64]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	c.p.Store(&m)
}

// ids is the followed chats, sorted.
func (c *chatSet) ids() []int64 {
	m := c.p.Load()
	if m == nil {
		return nil
	}
	out := make([]int64, 0, len(*m))
	for id := range *m {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// envChannels is the channel list the env gave before the dashboard owned
// it: TG_CHAT_IDS, with names from STRAT_TG_CHANNELS and the wait setting
// from STRAT_TG_WAIT_ACTIVE (both read by stratengine too).
func envChannels(ids, visionChats []int64) []model.TGChannel {
	names := map[int64]string{}
	for _, pair := range strings.Split(config.GetEnv("STRAT_TG_CHANNELS", ""), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok {
			continue
		}
		if id, ok := normalizeChatID(k); ok {
			names[id] = strings.ToUpper(strings.TrimSpace(v))
		}
	}
	wait := map[string]bool{}
	for _, n := range strings.Split(strings.ToUpper(config.GetEnv("STRAT_TG_WAIT_ACTIVE", "")), ",") {
		wait[strings.TrimSpace(n)] = true
	}
	out := make([]model.TGChannel, 0, len(ids))
	for _, id := range ids {
		name := names[id]
		if name == "" {
			name = fmt.Sprintf("%s%d", model.TGChannelPrefix, id)
		}
		out = append(out, model.TGChannel{ChatID: id, Strategy: name, WaitActive: wait[name] || (names[id] == "" && wait["TELEGRAM_SIGNAL"]),
			Vision: slices.Contains(visionChats, id)})
	}
	return out
}

// loadChannels reads the dashboard's channel list, seeding it once from
// the env when Redis has none, and follows it.
func (svc *Service) loadChannels(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if seed, err := json.Marshal(envChannels(svc.cfg.ChatIDs, svc.cfg.VisionChats)); err == nil && len(svc.cfg.ChatIDs) > 0 {
		if ok, err := svc.rdb.SetNX(ctx, model.TGChannelsKey, seed, 0).Result(); err == nil && ok {
			log.Printf("[tgsignal] 📡 channel list seeded from TG_CHAT_IDS %v; edit it on the dashboard from now on", svc.cfg.ChatIDs)
		}
	}
	raw, err := svc.rdb.Get(ctx, model.TGChannelsKey).Result()
	if err != nil {
		if err != redis.Nil {
			log.Printf("[tgsignal] ⚠️ channel list: %v (following TG_CHAT_IDS)", err)
		}
		return
	}
	svc.applyChannels(raw)
}

// applyChannels follows the chats of a channel list (JSON []TGChannel).
// Paused channels stay followed: their open trades still need follow-ups;
// stratengine refuses their new calls.
func (svc *Service) applyChannels(raw string) {
	var list []model.TGChannel
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		log.Printf("[tgsignal] ⚠️ channel list refused: %v", err)
		return
	}
	list, err := model.ValidateTGChannels(list)
	if err != nil {
		log.Printf("[tgsignal] ⚠️ channel list refused: %v", err)
		return
	}
	ids := make([]int64, len(list))
	var vision []int64
	for i, c := range list {
		ids[i] = c.ChatID
		if c.Vision {
			vision = append(vision, c.ChatID)
		}
	}
	slices.Sort(ids)
	slices.Sort(vision)
	// Before the "same chats" return: a vision switch alone counts.
	if !slices.Equal(vision, svc.h.chats.visionIDs()) {
		svc.h.chats.setVision(vision)
		log.Printf("[tgsignal] 🖼 images read in chats %v", vision)
	}
	if slices.Equal(ids, svc.h.chats.ids()) {
		return
	}
	svc.h.chats.set(ids)
	if svc.status != nil {
		svc.status.setChats(ids)
	}
	log.Printf("[tgsignal] 📡 following chats %v", ids)
	select {
	case svc.chatsChanged <- struct{}{}:
	default:
	}
}

// channelsLoop follows dashboard edits of the channel list.
func (svc *Service) channelsLoop(ctx context.Context) {
	for ctx.Err() == nil {
		sub := svc.rdb.Subscribe(ctx, model.TGChannelsChannel)
		for msg := range sub.Channel() {
			svc.applyChannels(msg.Payload)
		}
		_ = sub.Close()
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// pollerLoop runs the channel poller and restarts it when the followed
// chats change.
func (svc *Service) pollerLoop(ctx context.Context, api *tg.Client) {
	for ctx.Err() == nil {
		pctx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			svc.runPoller(pctx, api)
		}()
		select {
		case <-ctx.Done():
		case <-svc.chatsChanged:
			log.Printf("[tgsignal] 🔁 followed chats changed: restarting the channel poll")
		}
		stop()
		<-done
	}
}

// dialogsRefresh is how often the joined channels are listed for the
// dashboard's "add channel" picker.
const dialogsRefresh = 30 * time.Minute

// dialogsLoop publishes the channels and groups the account has joined
// (TGDialogsKey) and the followed chats' titles, at start and every
// dialogsRefresh.
func (svc *Service) dialogsLoop(ctx context.Context, api *tg.Client) {
	t := time.NewTicker(dialogsRefresh)
	defer t.Stop()
	for {
		if list, err := listDialogs(ctx, api); err != nil {
			log.Printf("[tgsignal] ⚠️ dialog list: %v", err)
		} else {
			svc.publishDialogs(ctx, list)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (svc *Service) publishDialogs(ctx context.Context, list []model.TGDialog) {
	titles := make(map[int64]string, len(list))
	for _, d := range list {
		titles[d.ChatID] = d.Title
	}
	if svc.status != nil {
		svc.status.setTitles(titles)
	}
	b, err := json.Marshal(list)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := svc.rdb.Set(ctx, model.TGDialogsKey, b, 0).Err(); err != nil {
		log.Printf("[tgsignal] dialog list: %v", err)
	}
}

// maxDialogs bounds the dialog scan (FLOOD_WAIT safety).
const maxDialogs = 500

// listDialogs lists the channels and groups the account has joined.
func listDialogs(ctx context.Context, api *tg.Client) ([]model.TGDialog, error) {
	var out []model.TGDialog
	seen := 0
	err := dialogs.NewQueryBuilder(api).GetDialogs().BatchSize(100).ForEach(ctx, func(_ context.Context, e dialogs.Elem) error {
		seen++
		switch p := e.Peer.(type) {
		case *tg.InputPeerChannel:
			if ch, ok := e.Entities.Channel(p.ChannelID); ok {
				out = append(out, model.TGDialog{ChatID: p.ChannelID, Title: ch.Title, Channel: true})
			}
		case *tg.InputPeerChat:
			if c, ok := e.Entities.Chat(p.ChatID); ok {
				out = append(out, model.TGDialog{ChatID: p.ChatID, Title: c.Title})
			}
		}
		if seen >= maxDialogs {
			return errFoundAll
		}
		return nil
	})
	if err == errFoundAll {
		err = nil
	}
	slices.SortFunc(out, func(a, b model.TGDialog) int {
		return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	})
	return out, err
}
