package tgsignal

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"trading-systemv1/internal/clockcheck"

	"github.com/go-redis/redis/v8"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"

	"trading-systemv1/internal/model"
	redisstore "trading-systemv1/internal/store/redis"
)

// Service follows the configured Telegram chats as the logged-in user,
// publishes each buy call on model.TGSignalChannel and each follow-up on
// model.TGFollowUpChannel, and keeps the review log.
type Service struct {
	cfg     Config
	rdb     *redis.Client
	journal *Journal
	status  *statusTracker
	h       *handler
	// out sends calls and follow-ups, again when Redis is away.
	out *outbox
	// lastOutcome is the newest outcome applied (onOutcome; one reader).
	lastOutcome string
	// stageMu serializes addStage's read-modify-write (outcomeLoop and
	// the handler's notes both append).
	stageMu sync.Mutex
	// seenBy notes whether push or poll brought each message first.
	seenBy deliveries
	// chatsChanged restarts the channel poll after a dashboard edit.
	chatsChanged chan struct{}
	// api is the logged-in Telegram client (photo downloads); nil before.
	api atomic.Pointer[tg.Client]
	// backup mirrors the followed-channel list to durable cross-VM storage
	// (MEGA) and restores it on a fresh Redis; nil without MEGA credentials.
	backup channelStore
	// lexBackup does the same for the learnt lexicon shapes (tgsignal:lexlearn).
	lexBackup channelStore
	// lexBackupLast is the last learnt-shape blob mirrored to MEGA, so an
	// unchanged periodic flush uploads nothing.
	lexBackupMu   sync.Mutex
	lexBackupLast []byte
}

// New builds the service. The session file must exist (tglogin).
func New(cfg Config) (*Service, error) {
	if seeded, err := cfg.SeedSession(); err != nil {
		return nil, err
	} else if seeded {
		log.Printf("[tgsignal] session written to %s from TG_SESSION_B64", cfg.SessionPath)
	}
	if _, err := os.Stat(cfg.SessionPath); err != nil {
		return nil, fmt.Errorf("no Telegram session at %s — run: go run ./cmd/tools/tglogin", cfg.SessionPath)
	}
	journal, err := OpenJournal(cfg.JournalPath)
	if err != nil {
		return nil, fmt.Errorf("journal %s: %w", cfg.JournalPath, err)
	}
	svc := &Service{cfg: cfg, rdb: redis.NewClient(&redis.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPassword}), journal: journal}
	svc.backup = newMegaChannelStore(cfg.MegaEmail, cfg.MegaPassword, cfg.MegaRootDir, channelBackupName)
	svc.lexBackup = newMegaChannelStore(cfg.MegaEmail, cfg.MegaPassword, cfg.MegaRootDir, lexBackupName)
	if svc.backup != nil {
		log.Printf("[tgsignal] ☁️ channel list + learnt lexicon backed up to MEGA (mega:/%s/state/)", cfg.MegaRootDir)
	}

	var reader CallReader
	if cfg.LLM {
		r := NewOpenAIReader(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel, cfg.LLMReason)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := r.CheckModel(ctx)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("LLM %s: %w", cfg.LLMBaseURL, err)
		}
		reader = r
		log.Printf("[tgsignal] 🧠 LLM reader on: %s at %s", cfg.LLMModel, cfg.LLMBaseURL)
	} else {
		log.Printf("[tgsignal] LLM reader off (TG_LLM=off): regex only, follow-ups ignored")
	}
	svc.out = newOutbox(svc.sendItem, svc.noteOutbox)
	svc.status = newStatusTracker(cfg)
	svc.h = newHandler(cfg, reader, journal, svc.publishCall, svc.publishFollowUp)
	svc.h.prepare = svc.publishPrepare
	svc.h.started, svc.h.lateExitMax = time.Now(), cfg.LateExitMax
	svc.h.status, svc.h.sink = svc.status, svc.showMessage
	svc.h.note = func(key, line string) { svc.addOutcome(context.Background(), key, line) }
	svc.h.alert = operatorAlert()
	if cfg.Learn {
		l := newLearner(cfg.LearnMinAgree, cfg.LearnMinDays, istLoc())
		l.alert, l.save = svc.h.alert, svc.saveShape
		svc.h.learn, svc.status.learn = l, l
	}
	svc.h.stage = func(key string, st model.TGStage) { svc.addStage(context.Background(), key, st) }
	svc.status.sched = svc.h.sched
	svc.h.img = &imageTools{
		fetch: func(ctx context.Context, ref *photoRef) ([]byte, error) {
			api := svc.api.Load()
			if api == nil {
				return nil, fmt.Errorf("telegram not connected")
			}
			return downloadPhoto(ctx, api, ref)
		},
		ocr:       tesseractOCR(),
		maxPerDay: cfg.VisionMaxPerDay,
	}
	svc.status.img = svc.h.img
	if cfg.VisionModel != "" {
		v := newVisionReader(cfg.VisionBaseURL, cfg.VisionAPIKey, cfg.VisionModel)
		svc.h.img.vision = v.Read
	}
	log.Printf("[tgsignal] 🖼 images of vision chats: OCR %v, vision model %q (max %d/chat/day)",
		svc.h.img.ocr != nil, cfg.VisionModel, cfg.VisionMaxPerDay)
	if cfg.LLM {
		for _, e := range cfg.LLMExtra {
			e = e.withDefaults(cfg)
			reason := ""
			if e.Model == cfg.LLMModel {
				reason = cfg.LLMReason // reasoning_effort only for the same model
			}
			r := NewOpenAIReader(e.BaseURL, e.APIKey, e.Model, reason)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			err := r.CheckModel(ctx)
			cancel()
			if err != nil {
				log.Printf("[tgsignal] ⚠️ LLM %s (%s at %s) skipped: %v", e.Env, e.Model, e.BaseURL, err)
				continue
			}
			name := hostOf(e.BaseURL) + " " + e.Env
			svc.h.sched.addProvider(name, r, llmLimits{TPM: e.TPM, RPM: e.RPM, TPD: e.TPD})
			log.Printf("[tgsignal] 🧠 LLM %s: %s at %s (%d tokens/min)", e.Env, e.Model, e.BaseURL, e.TPM)
		}
	}
	if cfg.ctxOn() {
		e := cfg.ctxEndpoint()
		r := NewFastContextReader(e.BaseURL, e.APIKey, e.Model, cfg.LLMCtxReason)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := r.CheckModel(ctx)
		cancel()
		if err != nil {
			log.Printf("[tgsignal] ⚠️ fast context LLM %s at %s skipped (main model reads context): %v", e.Model, e.BaseURL, err)
		} else {
			svc.h.setContextReader(hostOf(e.BaseURL)+" ctx", r, llmLimits{TPM: e.TPM, RPM: e.RPM, Workers: cfg.LLMWorkers})
			log.Printf("[tgsignal] ⚡ fast context LLM: %s at %s (%d tokens/min)", e.Model, e.BaseURL, e.TPM)
		}
	}
	return svc, nil
}

func (svc *Service) publishCall(sig model.TGSignal) error {
	sig.RecvLagMS = recvLagMS(sig.SentAt, sig.ReceivedAt)
	return svc.publishJSON(outItem{channel: model.TGSignalChannel, stream: model.TGSignalStream, chat: sig.ChatID, msgID: sig.MsgID,
		what: "call", expires: expiresAt(sig.ReceivedAt, sig.ForNextDay)}, sig)
}

// publishPrepare sends c on model.TGPrepareChannel in the background: the
// LLM read must not wait for it, and losing it only costs time.
func (svc *Service) publishPrepare(c model.TGSignal) {
	go func() {
		b, err := json.Marshal(c)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := svc.rdb.Publish(ctx, model.TGPrepareChannel, b).Err(); err != nil {
			log.Printf("[tgsignal] prepare %s: %v", c.Key(), err)
		}
	}()
}

func (svc *Service) publishFollowUp(f model.TGFollowUp) error {
	f.PublishedAt = time.Now()
	f.RecvLagMS = recvLagMS(f.SentAt, f.ReceivedAt)
	expires := expiresAt(f.ReceivedAt, f.Action.Closes())
	if f.Late() {
		expires = f.LateUntil
	}
	return svc.publishJSON(outItem{channel: model.TGFollowUpChannel, stream: model.TGFollowUpStream, chat: f.ChatID, msgID: f.MsgID,
		what: string(f.Action), closes: f.Action.Closes(), expires: expires}, f)
}

// recvLagMS is model.TGRecvLagMS with this host's last measured clock
// offset (clockcheck.Loop runs in cmd/tgsignal).
func recvLagMS(sent, recv time.Time) int64 {
	return model.TGRecvLagMS(sent, recv, clockcheck.Offset())
}

// tgStreamMaxLen caps each Telegram stream (approximate trim): days of
// calls and follow-ups.
const tgStreamMaxLen = 2000

// publishJSON sends v as it. Redis being away is no error: the message
// waits in the outbox and is sent again.
func (svc *Service) publishJSON(it outItem, v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	it.payload = payload
	svc.out.publish(context.Background(), it)
	return nil
}

// tgResendLook is how many of a stream's newest entries a resend checks
// for a message that arrived although its send failed (a timeout).
const tgResendLook = 100

// sendItem appends it to the event stream stratengine reads and, for a
// switch back (STRAT_TG_EVENTS=off), to the older stream of its kind, both
// or neither; it is also published on its channel. Only the streams decide
// whether it was sent.
func (svc *Service) sendItem(ctx context.Context, it outItem, retry bool) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	typ := model.TGEventFollowUp
	if it.stream == model.TGSignalStream {
		typ = model.TGEventCall
	}
	event, err := json.Marshal(model.TGEvent{V: model.TGEventVersion, Type: typ, Key: model.TGMsgKey(it.chat, it.msgID), Data: it.payload})
	if err != nil {
		return err
	}
	if retry {
		last, err := svc.rdb.XRevRangeN(ctx, model.TGEventStream, "+", "-", tgResendLook).Result()
		if err != nil {
			return err
		}
		for _, m := range last {
			if p, ok := m.Values["p"].(string); ok && p == string(event) {
				return nil
			}
		}
	}
	pipe := svc.rdb.TxPipeline()
	var adds []*redis.StringCmd
	for _, e := range []struct {
		stream  string
		payload []byte
	}{{model.TGEventStream, event}, {it.stream, it.payload}} {
		adds = append(adds, pipe.XAdd(ctx, &redis.XAddArgs{Stream: e.stream, MaxLen: tgStreamMaxLen, Approx: true, Values: map[string]any{"p": e.payload}}))
	}
	pipe.Publish(ctx, it.channel, it.payload)
	_, _ = pipe.Exec(ctx)
	for _, add := range adds {
		if err := add.Err(); err != nil {
			return err
		}
	}
	return nil
}

// Run connects and follows the chats until ctx ends. Telegram reconnects
// inside the client; a returned error ends the process (air restarts it).
func (svc *Service) Run(ctx context.Context) error {
	defer svc.rdb.Close()
	defer svc.journal.Close()
	svc.chatsChanged = make(chan struct{}, 1)
	svc.catchUpOutcomes(ctx) // before loadChannels reopens the calls
	svc.loadChannels(ctx)
	svc.restoreLexShapes(ctx)
	svc.loadShapes(ctx)
	go svc.channelsLoop(ctx)
	go svc.lexLearnLoop(ctx)
	go svc.lexBackupLoop(ctx)
	go svc.outcomeLoop(ctx)
	go svc.out.run(ctx)
	go svc.statusLoop(ctx)
	defer svc.publishStatus() // final "disconnected" state

	d := tg.NewUpdateDispatcher()
	gaps := updates.New(updates.Config{Handler: d})
	d.OnNewMessage(func(ctx context.Context, _ tg.Entities, u *tg.UpdateNewMessage) error {
		svc.onMessage(ctx, u.Message, false)
		return nil
	})
	d.OnNewChannelMessage(func(ctx context.Context, _ tg.Entities, u *tg.UpdateNewChannelMessage) error {
		svc.onMessage(ctx, u.Message, false)
		return nil
	})
	d.OnEditMessage(func(ctx context.Context, _ tg.Entities, u *tg.UpdateEditMessage) error {
		svc.onMessage(ctx, u.Message, true)
		return nil
	})
	d.OnEditChannelMessage(func(ctx context.Context, _ tg.Entities, u *tg.UpdateEditChannelMessage) error {
		svc.onMessage(ctx, u.Message, true)
		return nil
	})
	// Deletes in channels and supergroups (calls groups are these): a
	// deleted call is withdrawn. Basic-group deletes carry no chat id and
	// are not followed.
	d.OnDeleteChannelMessages(func(ctx context.Context, _ tg.Entities, u *tg.UpdateDeleteChannelMessages) error {
		svc.h.r.deleted(u.ChannelID, u.Messages, time.Now())
		return nil
	})

	client := telegram.NewClient(svc.cfg.APIID, svc.cfg.APIHash, telegram.Options{
		SessionStorage: &session.FileStorage{Path: svc.cfg.SessionPath},
		UpdateHandler:  gaps,
	})
	return client.Run(ctx, func(ctx context.Context) error {
		status, err := client.Auth().Status(ctx)
		if err != nil {
			return fmt.Errorf("auth status: %w", err)
		}
		if !status.Authorized {
			return fmt.Errorf("session %s not logged in — run: go run ./cmd/tools/tglogin", svc.cfg.SessionPath)
		}
		log.Printf("[tgsignal] 🟢 logged in as %s, following chats %v (Telegram DC %d)", status.User.Username, svc.h.chats.ids(), client.Config().ThisDC)
		name := status.User.Username
		if name == "" {
			name = strings.TrimSpace(status.User.FirstName + " " + status.User.LastName)
		}
		svc.status.telegramUp(name, time.Now())
		svc.publishStatus()
		svc.api.Store(client.API())
		pollCtx, stopPoll := context.WithCancel(ctx)
		defer stopPoll()
		go svc.pollerLoop(pollCtx, client.API())
		go svc.dialogsLoop(pollCtx, client.API())
		err = gaps.Run(ctx, client.API(), status.User.ID, updates.AuthOptions{})
		svc.status.telegramDown(err)
		return err
	})
}

func (svc *Service) onMessage(_ context.Context, m tg.MessageClass, edited bool) {
	svc.deliver(m, edited, srcPush)
}

// onPolled takes a message the channel poller found.
func (svc *Service) onPolled(m tg.MessageClass, edited bool) {
	svc.deliver(m, edited, srcPoll)
}

func (svc *Service) deliver(m tg.MessageClass, edited bool, src string) {
	msg, ok := m.(*tg.Message)
	if !ok || msg.Out {
		return
	}
	in, ok := toInMsg(msg, edited)
	if !ok || !svc.h.chats.has(in.ChatID) {
		return
	}
	now := time.Now()
	if first, ok := svc.seenBy.note(seenKey(in), src, now); ok && first.src == srcPoll {
		if late := now.Sub(first.at); late >= time.Second {
			log.Printf("[tgsignal] ⚡ poll beat push by %s for %d:%d (sent %s ago)",
				late.Round(100*time.Millisecond), in.ChatID, in.MsgID, now.Sub(in.Sent).Round(time.Second))
		}
	}
	// dispatch never waits for the LLM: reads run on the scheduler. A
	// copy already seen (from the other source) is dropped there.
	svc.h.r.dispatch(in, now)
}

func toInMsg(msg *tg.Message, edited bool) (inMsg, bool) {
	in := inMsg{MsgID: msg.ID, Text: msg.Message, Sent: time.Unix(int64(msg.Date), 0), Edited: edited}
	if media, ok := msg.GetMedia(); ok {
		in.Photo = photoOf(media)
	}
	switch p := msg.PeerID.(type) {
	case *tg.PeerChannel:
		in.ChatID = p.ChannelID
	case *tg.PeerChat:
		in.ChatID = p.ChatID
	default:
		return in, false
	}
	if edited {
		in.Posted = in.Sent
		if ed, ok := msg.GetEditDate(); ok {
			in.Sent = time.Unix(int64(ed), 0)
		}
	}
	if r, ok := msg.ReplyTo.(*tg.MessageReplyHeader); ok {
		if id, ok := r.GetReplyToMsgID(); ok {
			in.ReplyTo = id
		}
	}
	return in, true
}

// catchUpOutcomes applies the outcomes stratengine sent while tgsignal was
// down. It runs before the calls are reopened from the journal, which needs
// them there: a call whose ARMED was missed would not reopen.
func (svc *Service) catchUpOutcomes(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	n, err := redisstore.CatchUpStream(ctx, svc.rdb, "tgsignal", model.TGOutcomeStream, model.TGOutcomeStreamLastKey,
		func(p string) { svc.onOutcome(ctx, p, false) })
	if err != nil {
		log.Printf("[tgsignal] ⚠️ outcomes of the downtime: %v", err)
	}
	if n > 0 {
		log.Printf("[tgsignal] applied %d outcome(s) sent while tgsignal was down", n)
	}
}

// outcomeLoop applies stratengine's outcomes as they come.
func (svc *Service) outcomeLoop(ctx context.Context) {
	redisstore.FollowStream(ctx, svc.rdb, "tgsignal", model.TGOutcomeStream, model.TGOutcomeStreamLastKey,
		func(p string) { svc.onOutcome(ctx, p, true) })
}

// onOutcome writes one outcome into the review log, the call's trade
// context and its timeline. live: it was not read late after a downtime, so
// its delay counts. A repeat of the last outcome (a send tried again after
// a timeout) is dropped.
func (svc *Service) onOutcome(ctx context.Context, payload string, live bool) {
	if payload == svc.lastOutcome {
		return
	}
	svc.lastOutcome = payload
	var o model.TGOutcome
	if err := json.Unmarshal([]byte(payload), &o); err != nil {
		return
	}
	chat, id, ok := splitCallKey(o.CallKey)
	if !ok {
		return
	}
	at, now := o.TS, time.Now()
	if at.IsZero() {
		at = now
	} else if live && svc.status != nil {
		svc.status.outcome(now.Sub(at), now)
	}
	svc.h.ctxs.applyOutcome(o, at)
	line := outcomeLine(o)
	if err := svc.journal.AddOutcome(chat, id, line); err != nil {
		log.Printf("[tgsignal] journal outcome: %v", err)
	}
	svc.addOutcome(ctx, o.CallKey, line)
	svc.addStage(ctx, o.CallKey, model.TGStage{Event: o.Event, MS: o.MS, TS: o.TS, Detail: o.Detail, Exchange: o.Exchange, Token: o.Token, ExitKind: o.ExitKind})
}

// outcomeLine is "15:04:05 EVENT +1234ms: detail" (no +ms when unknown).
func outcomeLine(o model.TGOutcome) string {
	line := o.TS.In(time.Local).Format("15:04:05") + " " + o.Event
	if o.MS > 0 {
		line += fmt.Sprintf(" +%dms", o.MS)
	}
	if o.Detail != "" {
		line += ": " + o.Detail
	}
	return line
}

func splitCallKey(k string) (int64, int, bool) {
	a, b, ok := strings.Cut(k, ":")
	if !ok {
		return 0, 0, false
	}
	chat, err1 := strconv.ParseInt(a, 10, 64)
	id, err2 := strconv.Atoi(b)
	return chat, id, err1 == nil && err2 == nil
}

// statusLoop refreshes the dashboard status key until ctx ends. The key
// expires, so a stopped service shows as not running.
func (svc *Service) statusLoop(ctx context.Context) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		svc.publishStatus()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (svc *Service) publishStatus() {
	b, err := json.Marshal(svc.status.snapshot(time.Now()))
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := svc.rdb.Set(ctx, model.TGStatusKey, b, time.Minute).Err(); err != nil {
		log.Printf("[tgsignal] status: %v", err)
	}
}

// tgMessagesKept is how many messages the dashboard list keeps.
const tgMessagesKept = 100

// showMessage puts a message at the head of the dashboard list.
func (svc *Service) showMessage(v model.TGMessageView) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pipe := svc.rdb.TxPipeline()
	pipe.LPush(ctx, model.TGMessagesKey, b)
	pipe.LTrim(ctx, model.TGMessagesKey, 0, tgMessagesKept-1)
	if model.TGTradeVerdict(v.Verdict) {
		// The group's own history: noise in other groups never pushes
		// its trades out.
		k := model.TGChatMessagesKey(v.ChatID)
		pipe.LPush(ctx, k, b)
		pipe.LTrim(ctx, k, 0, model.TGChatMessagesKept-1)
		pipe.Expire(ctx, k, model.TGHistoryDays*24*time.Hour)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		log.Printf("[tgsignal] dashboard list: %v", err)
	}
}

// addOutcome appends an outcome line to the call's entry in the outcomes
// hash (kept model.TGHistoryDays).
func (svc *Service) addOutcome(ctx context.Context, callKey, line string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	prev, _ := svc.rdb.HGet(ctx, model.TGOutcomesKey, callKey).Result()
	if prev != "" {
		line = prev + " | " + line
	}
	pipe := svc.rdb.TxPipeline()
	pipe.HSet(ctx, model.TGOutcomesKey, callKey, line)
	pipe.Expire(ctx, model.TGOutcomesKey, model.TGHistoryDays*24*time.Hour)
	if _, err := pipe.Exec(ctx); err != nil {
		log.Printf("[tgsignal] outcome: %v", err)
	}
}

// addStage appends a step to the call's timeline (kept two days).
// outcomeLoop and the handler's notes write it, under stageMu.
func (svc *Service) addStage(ctx context.Context, callKey string, st model.TGStage) {
	svc.stageMu.Lock()
	defer svc.stageMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var stages []model.TGStage
	if prev, err := svc.rdb.HGet(ctx, model.TGTimelineKey, callKey).Result(); err == nil {
		_ = json.Unmarshal([]byte(prev), &stages)
	}
	b, err := json.Marshal(append(stages, st))
	if err != nil {
		return
	}
	pipe := svc.rdb.TxPipeline()
	pipe.HSet(ctx, model.TGTimelineKey, callKey, b)
	pipe.Expire(ctx, model.TGTimelineKey, model.TGHistoryDays*24*time.Hour)
	if _, err := pipe.Exec(ctx); err != nil {
		log.Printf("[tgsignal] timeline: %v", err)
	}
}
