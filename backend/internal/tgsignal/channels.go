package tgsignal

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"

	"trading-systemv1/internal/model"
)

// chatSet is the followed chats, swapped whole when the dashboard edits
// the list; reads (every message) take no lock.
type chatSet struct {
	p atomic.Pointer[map[int64]bool]
	// price: chats that buy on price, no caller confirmation
	// (TGChannel.BuyOnPrice).
	price atomic.Pointer[map[int64]bool]
	// needSL, needTarget: chats whose calls are bought only with the
	// caller's own stop / target (TGChannel.NeedSL, NeedTarget).
	needSL, needTarget atomic.Pointer[map[int64]bool]
}

func (c *chatSet) needs(id int64) (sl, target bool) {
	if m := c.needSL.Load(); m != nil {
		sl = (*m)[id]
	}
	if m := c.needTarget.Load(); m != nil {
		target = (*m)[id]
	}
	return sl, target
}

func (c *chatSet) setNeeds(sl, target []int64) {
	c.needSL.Store(idSet(sl))
	c.needTarget.Store(idSet(target))
}

func idSet(ids []int64) *map[int64]bool {
	m := make(map[int64]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return &m
}

// buysOnPrice reports a chat the dashboard marks buy-on-price.
func (c *chatSet) buysOnPrice(id int64) bool {
	if m := c.price.Load(); m != nil {
		return (*m)[id]
	}
	return false
}

func (c *chatSet) setPrice(ids []int64) { c.price.Store(idSet(ids)) }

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

func (c *chatSet) set(ids []int64) { c.p.Store(idSet(ids)) }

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

// loadChannels reads the dashboard's channel list and follows it. The list is
// managed entirely on the dashboard: Redis is the source of truth, and on a
// fresh Redis (a VM move leaves it empty) it is restored from the MEGA backup.
// There is no env seed — nothing is followed until the dashboard holds a list.
// A list already in Redis stays authoritative and is mirrored to MEGA.
func (svc *Service) loadChannels(ctx context.Context) {
	// MEGA login can be slow on a fresh volume; keep the restore bounded but
	// generous. A plain Redis GET returns well within this.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	redisRaw, redisErr := svc.rdb.Get(ctx, model.TGChannelsKey).Result()

	var restore func() ([]byte, error)
	if svc.backup != nil {
		restore = func() ([]byte, error) { return svc.backup.loadRaw(ctx) }
	}

	raw, source := chooseChannelSource(redisRaw, redisErr, restore)
	if raw == nil {
		if redisErr != nil && redisErr != redis.Nil {
			log.Printf("[tgsignal] ⚠️ channel list: %v", redisErr)
		} else {
			log.Printf("[tgsignal] 📡 no channel list yet; add channels on the dashboard (Telegram → Manage)")
		}
		return
	}

	if source == "mega" {
		// Write the restored list back into Redis and announce it so the
		// gateway and stratengine converge on it live, not just on their
		// own startup reads.
		if err := svc.rdb.Set(ctx, model.TGChannelsKey, raw, 0).Err(); err != nil {
			log.Printf("[tgsignal] channel list: could not write restored list to Redis: %v", err)
		} else {
			_ = svc.rdb.Publish(ctx, model.TGChannelsChannel, raw).Err()
		}
		log.Printf("[tgsignal] 📡 channel list restored from MEGA (%d channels); edit it on the dashboard", countChannels(raw))
	}
	svc.applyChannels(string(raw))

	// A list that was already in Redis (this VM kept it) may never have been
	// backed up; ensure MEGA holds the current copy so the next VM move keeps it.
	if source == "redis" {
		go svc.ensureBackup(string(raw))
	}
}

// chooseChannelSource decides, at startup, where the followed-channel list
// comes from. redisRaw/redisErr are the result of GET TGChannelsKey; restore
// reads the MEGA backup (nil when no backup is configured). It returns the
// chosen JSON and a short source label ("redis", "mega", or "" when none is
// available). There is no env fallback: the list is dashboard-managed.
func chooseChannelSource(redisRaw string, redisErr error,
	restore func() ([]byte, error)) (raw []byte, source string) {

	if redisErr == nil && strings.TrimSpace(redisRaw) != "" {
		return []byte(redisRaw), "redis"
	}
	if restore != nil {
		if b, err := restore(); err != nil {
			log.Printf("[tgsignal] channel backup restore failed: %v", err)
		} else if validChannelList(b) {
			return b, "mega"
		}
	}
	return nil, ""
}

// validChannelList reports a non-empty, parseable channel list.
func validChannelList(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var list []model.TGChannel
	if err := json.Unmarshal(raw, &list); err != nil {
		return false
	}
	list, err := model.ValidateTGChannels(list)
	return err == nil && len(list) > 0
}

// countChannels is the number of channels in a list, or 0 on bad JSON.
func countChannels(raw []byte) int {
	var list []model.TGChannel
	if json.Unmarshal(raw, &list) != nil {
		return 0
	}
	return len(list)
}

// ensureBackup uploads raw to MEGA when the stored copy is missing or differs,
// so a list that only ever lived in this VM's Redis becomes durable. Best
// effort; runs off the startup path.
func (svc *Service) ensureBackup(raw string) {
	if svc.backup == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if cur, err := svc.backup.loadRaw(ctx); err == nil &&
		bytes.Equal(bytes.TrimSpace(cur), bytes.TrimSpace([]byte(raw))) {
		return // already backed up
	}
	if err := svc.backup.saveRaw(ctx, []byte(raw)); err != nil {
		log.Printf("[tgsignal] channel backup: %v", err)
		return
	}
	log.Printf("[tgsignal] ☁️ channel list backed up to MEGA (%d channels)", countChannels([]byte(raw)))
}

// backupChannels mirrors an edited channel list to MEGA, off the follow path.
func (svc *Service) backupChannels(raw string) {
	if svc.backup == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if err := svc.backup.saveRaw(ctx, []byte(raw)); err != nil {
			log.Printf("[tgsignal] channel backup: %v", err)
			return
		}
		log.Printf("[tgsignal] ☁️ channel list backed up to MEGA (%d channels)", countChannels([]byte(raw)))
	}()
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
	var price, needSL, needTarget []int64
	for i, c := range list {
		ids[i] = c.ChatID
		if c.BuyOnPrice {
			price = append(price, c.ChatID)
		}
		if c.NeedSL {
			needSL = append(needSL, c.ChatID)
		}
		if c.NeedTarget {
			needTarget = append(needTarget, c.ChatID)
		}
	}
	svc.h.chats.setPrice(price)
	svc.h.chats.setNeeds(needSL, needTarget)
	slices.Sort(ids)
	if slices.Equal(ids, svc.h.chats.ids()) {
		return
	}
	// Before the chats are followed, so their first message already finds
	// its call.
	svc.reopenContexts(ids)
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

// reopenContexts restores the trade contexts of the chats in ids that are
// not followed yet from today's journal: every chat at start, a newly added
// one later.
func (svc *Service) reopenContexts(ids []int64) {
	var added []int64
	for _, id := range ids {
		if !svc.h.chats.has(id) {
			added = append(added, id)
		}
	}
	n, err := svc.h.ctxs.load(svc.journal, added, svc.cfg.Defaults(), time.Now())
	if err != nil {
		log.Printf("[tgsignal] trade contexts from the journal: %v", err)
	}
	if n > 0 {
		log.Printf("[tgsignal] reopened %d trade context(s) from today's journal", n)
	}
}

// channelsLoop follows dashboard edits of the channel list.
func (svc *Service) channelsLoop(ctx context.Context) {
	for ctx.Err() == nil {
		sub := svc.rdb.Subscribe(ctx, model.TGChannelsChannel)
		for msg := range sub.Channel() {
			svc.applyChannels(msg.Payload)
			svc.backupChannels(msg.Payload)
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
