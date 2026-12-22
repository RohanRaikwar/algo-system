package tgsignal

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"time"

	"trading-systemv1/internal/model"
)

// The poller's place in each channel is kept in Redis (TGPollPosKey), so
// messages posted while tgsignal was down are fetched at the next start.
// They take the usual path: anything older than TG_MAX_AGE is journaled
// and never opens or confirms a trade (router.tooOld). Off with
// TG_CATCHUP=off.

const (
	// pollPosMaxAge: an older position is not used (a channel followed
	// again after weeks). Three days covers a weekend, as long as a call
	// parked for the next session is kept.
	pollPosMaxAge = 3 * 24 * time.Hour
	// pollPosEvery is the shortest time between two saves;
	// pollPosRefresh re-stamps the position of a quiet channel.
	pollPosEvery   = time.Second
	pollPosRefresh = 10 * time.Minute
)

// pollPos is one channel's saved position.
type pollPos struct {
	Pts int       `json:"pts"`
	At  time.Time `json:"at"`
}

// pollPositions saves and restores the poller's positions.
type pollPositions struct {
	svc       *Service
	saved     map[int64]pollPos
	lastTry   time.Time
	lastError time.Time
}

func newPollPositions(svc *Service) *pollPositions {
	return &pollPositions{svc: svc, saved: make(map[int64]pollPos)}
}

// save writes the positions that moved, once every message fetched up to
// them is handled: a crash before that fetches those messages again, and
// alreadyHandled drops the ones that were done.
func (s *pollPositions) save(ctx context.Context, p *channelPoller, now time.Time) {
	if !s.lastTry.IsZero() && now.Sub(s.lastTry) < pollPosEvery && now.After(s.lastTry) {
		return
	}
	moved := map[string]any{}
	next := map[int64]pollPos{}
	for id, pts := range p.positions() { // before isIdle: these are dispatched
		if old, ok := s.saved[id]; ok && old.Pts == pts && now.Sub(old.At) < pollPosRefresh {
			continue
		}
		v := pollPos{Pts: pts, At: now}
		b, err := json.Marshal(v)
		if err != nil {
			continue
		}
		moved[strconv.FormatInt(id, 10)], next[id] = b, v
	}
	if len(moved) == 0 || !s.svc.h.r.isIdle() {
		return
	}
	s.lastTry = now
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.svc.rdb.HSet(ctx, model.TGPollPosKey, moved).Err(); err != nil {
		if now.Sub(s.lastError) > time.Minute {
			s.lastError = now
			log.Printf("[tgsignal] ⚠️ save channel positions: %v", err)
		}
		return
	}
	for id, v := range next {
		s.saved[id] = v
	}
}

// resume moves the channels back to their saved positions.
func (s *pollPositions) resume(ctx context.Context, chans []*polledChannel, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	all, err := s.svc.rdb.HGetAll(ctx, model.TGPollPosKey).Result()
	if err != nil {
		log.Printf("[tgsignal] ⚠️ channel positions: %v; messages posted while tgsignal was down are not fetched", err)
		return
	}
	for _, c := range chans {
		var v pollPos
		raw, ok := all[strconv.FormatInt(c.id, 10)]
		if !ok || json.Unmarshal([]byte(raw), &v) != nil || v.Pts <= 0 || v.Pts >= c.pts || now.Sub(v.At) > pollPosMaxAge {
			continue
		}
		log.Printf("[tgsignal] ⏪ channel %d: reading on from %s (position %d, now %d)", c.id, v.At.In(istZone).Format("02 Jan 15:04:05"), v.Pts, c.pts)
		c.pts = v.Pts
	}
}

// positions is how far each channel's finished polls have read.
func (p *channelPoller) positions() map[int64]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[int64]int, len(p.chans))
	for _, c := range p.chans {
		if c.ready > 0 {
			out[c.id] = c.ready
		}
	}
	return out
}

// pollGap reports a channel with more missed messages than Telegram
// replays: only its latest ones were read.
func (h *handler) pollGap(id int64) {
	log.Printf("[tgsignal] ⚠️ channel %d: gap too long to replay, only its latest messages were read", id)
	if h.alert != nil && h.ctxs.hasOpen(id) {
		h.alert(fmt.Sprintf("Telegram chat %d: some messages were missed and cannot be fetched; check its open call(s) for an exit", id))
	}
}

// isIdle reports that every message taken so far is handled and journaled.
func (r *router) isIdle() bool {
	r.busyMu.Lock()
	defer r.busyMu.Unlock()
	return r.busy == 0
}

// alreadyHandled reports a message the process before this one journaled:
// the poller fetches the last ones again after a restart.
func (h *handler) alreadyHandled(m inMsg) bool {
	return h.journal != nil && m.Sent.Before(h.started) && h.journal.TextOf(m.ChatID, m.MsgID) == m.Text
}
