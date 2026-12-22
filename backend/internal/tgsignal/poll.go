package tgsignal

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// Telegram does not push every update of a large channel to a user
// account: official apps poll channels.getChannelDifference while a
// channel is open. gotd's update manager asks only after a gap or 15
// minutes idle, so a call could reach us minutes late. The poller asks
// every TG_POLL_INTERVAL for each followed channel, with its own pts,
// and hands what it finds to the same onMessage path; the router's
// newText drops whichever copy (push or poll) comes second.

// diffAPI is the one Telegram call the poller makes per tick.
type diffAPI interface {
	UpdatesGetChannelDifference(ctx context.Context, req *tg.UpdatesGetChannelDifferenceRequest) (tg.UpdatesChannelDifferenceClass, error)
}

// polledChannel is one followed channel and the pts we have read to.
type polledChannel struct {
	id   int64
	hash int64
	pts  int
	// title is the channel's name, for the dashboard.
	title string
	// last is when the channel was last asked; busy while a request for
	// it is in flight.
	last time.Time
	busy bool
	// ready is pts after the last finished request: its messages were
	// handed on (pollPositions).
	ready int
}

// channelPoller fetches each channel's difference and delivers messages.
type channelPoller struct {
	api     diffAPI
	chans   []*polledChannel
	deliver func(m tg.MessageClass, edited bool)
	// gap reports a channel whose missed messages Telegram cannot replay.
	gap   func(id int64)
	limit int
	// hot reports whether a channel has an open call (nil: every channel
	// is hot). Hot channels are asked first, every budget.every; cold
	// ones share what is left, at most every cold.
	hot    func(id int64) bool
	budget pollBudget
	mu     sync.Mutex // guards chans' last/busy/ready and budget
}

// pollBudget is the account-wide request budget of the poller: rps
// getChannelDifference calls a second, one channel per tick, so many
// channels never burst. A FLOOD_WAIT halves rps (floor 1); it climbs
// back by pollRecoverStep every pollRecoverEvery without one.
type pollBudget struct {
	max, rps   float64
	every      time.Duration // hot interval (TG_POLL_INTERVAL; idle outside market hours)
	cold       time.Duration // shortest cold interval (TG_POLL_COLD)
	floodUntil time.Time
	lastFlood  time.Time
	lastFloodD time.Duration
	lastChange time.Time
}

const (
	pollRecoverEvery = 10 * time.Minute
	pollRecoverStep  = 0.5
	pollMinRPS       = 1.0
	// pollColdShare of the budget is kept for cold channels when they need
	// it: a new call there is worthless after TG_MAX_AGE.
	pollColdShare = 0.25
)

func newPollBudget(rps float64, every, cold time.Duration) pollBudget {
	rps = max(rps, pollMinRPS)
	return pollBudget{max: rps, rps: rps, every: every, cold: cold}
}

// tick is the time between two requests.
func (b *pollBudget) tick() time.Duration {
	return time.Duration(float64(time.Second) / b.rps)
}

// flood books a FLOOD_WAIT of d at now: pause d, halve rps.
func (b *pollBudget) flood(now time.Time, d time.Duration) {
	b.floodUntil = now.Add(d)
	b.lastFlood, b.lastFloodD = now, d
	b.rps = max(pollMinRPS, b.rps/2)
	b.lastChange = now
}

// recover raises rps one step after a clean pollRecoverEvery.
func (b *pollBudget) recover(now time.Time) {
	if b.rps < b.max && now.Sub(b.lastChange) >= pollRecoverEvery {
		b.rps = min(b.max, b.rps+pollRecoverStep)
		b.lastChange = now
	}
}

// intervals is how often a hot and a cold channel is asked with nHot and
// nCold channels: hot every b.every unless their share of the budget cannot
// carry them (then they stretch), cold sharing what is left and never more
// often than b.cold. Cold channels keep pollColdShare of the budget, or
// what they need at b.cold when that is less.
func (b *pollBudget) intervals(nHot, nCold int) (hot, cold time.Duration) {
	hot = max(b.every, time.Millisecond)
	forHot := b.rps
	if nCold > 0 {
		need := float64(nCold) / max(b.cold, hot).Seconds()
		forHot -= min(need, b.rps*pollColdShare)
	}
	if nHot > 0 && float64(nHot)/hot.Seconds() > forHot {
		hot = time.Duration(float64(nHot) / forHot * float64(time.Second))
	}
	cold = max(b.cold, hot)
	if nCold > 0 {
		spare := b.rps
		if nHot > 0 {
			spare -= float64(nHot) / hot.Seconds()
		}
		spare = max(spare, 0.1) // cold channels are never starved for good
		cold = max(cold, time.Duration(float64(nCold)/spare*float64(time.Second)))
	}
	return hot, cold
}

// pick takes the channel to ask now, nil if none is due: hot channels
// first, then the most overdue. It marks it busy. now is also when a
// paused (FLOOD_WAIT) budget lets requests out again.
func (p *channelPoller) pick(now time.Time) *polledChannel {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now.Before(p.budget.floodUntil) {
		return nil
	}
	p.budget.recover(now)
	isHot := make([]bool, len(p.chans))
	nHot := 0
	for i, c := range p.chans {
		if p.hot == nil || p.hot(c.id) {
			isHot[i] = true
			nHot++
		}
	}
	hotEvery, coldEvery := p.budget.intervals(nHot, len(p.chans)-nHot)
	var best *polledChannel
	var bestHot bool
	var bestDue time.Time
	for i, c := range p.chans {
		if c.busy {
			continue
		}
		every := coldEvery
		if isHot[i] {
			every = hotEvery
		}
		due := c.last.Add(every)
		if now.Before(due) {
			continue
		}
		if best == nil || (isHot[i] && !bestHot) || (isHot[i] == bestHot && due.Before(bestDue)) {
			best, bestHot, bestDue = c, isHot[i], due
		}
	}
	if best != nil {
		best.busy, best.last = true, now
	}
	return best
}

// done ends c's request: a FLOOD_WAIT d pauses and slows the budget.
func (p *channelPoller) done(c *polledChannel, now time.Time, flood time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c.busy, c.ready = false, c.pts
	if flood > 0 {
		p.budget.flood(now, flood)
	}
}

// step asks the channel due at now, if any, and waits for it. It returns
// the FLOOD_WAIT seen (0 = none).
func (p *channelPoller) step(ctx context.Context, now time.Time) (time.Duration, error) {
	c := p.pick(now)
	if c == nil {
		return 0, nil
	}
	wait, err := p.pollChannel(ctx, c)
	p.done(c, now, wait)
	if err != nil {
		err = fmt.Errorf("channel %d: %w", c.id, err)
	}
	return wait, err
}

// state is the budget for the dashboard: rps now, hot and cold
// intervals, last FLOOD_WAIT.
func (p *channelPoller) state() (rps float64, hot, cold time.Duration, floodAt time.Time, flood time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	nHot := 0
	for _, c := range p.chans {
		if p.hot == nil || p.hot(c.id) {
			nHot++
		}
	}
	hot, cold = p.budget.intervals(nHot, len(p.chans)-nHot)
	return p.budget.rps, hot, cold, p.budget.lastFlood, p.budget.lastFloodD
}

// pollChannel drains one channel's difference (several calls while the
// server says it is not final, at most 5).
func (p *channelPoller) pollChannel(ctx context.Context, c *polledChannel) (time.Duration, error) {
	for range 5 {
		res, err := p.api.UpdatesGetChannelDifference(ctx, &tg.UpdatesGetChannelDifferenceRequest{
			Channel: &tg.InputChannel{ChannelID: c.id, AccessHash: c.hash},
			Filter:  &tg.ChannelMessagesFilterEmpty{},
			Pts:     c.pts,
			Limit:   p.limit,
		})
		if err != nil {
			if d, ok := tgerr.AsFloodWait(err); ok {
				return d, err
			}
			return 0, err
		}
		final := true
		switch r := res.(type) {
		case *tg.UpdatesChannelDifferenceEmpty:
			c.pts = r.Pts
		case *tg.UpdatesChannelDifference:
			for _, m := range r.NewMessages {
				p.deliver(m, false)
			}
			for _, u := range r.OtherUpdates {
				switch u := u.(type) {
				case *tg.UpdateNewChannelMessage:
					p.deliver(u.Message, false)
				case *tg.UpdateEditChannelMessage:
					p.deliver(u.Message, true)
				}
				// Deletes stay with the push path: a second delete would
				// withdraw a call twice.
			}
			c.pts, final = r.Pts, r.Final
		case *tg.UpdatesChannelDifferenceTooLong:
			// Too far behind: restart from the dialog's pts. The latest
			// messages come along; maxAge drops old ones.
			if d, ok := r.Dialog.(*tg.Dialog); ok {
				if pts, ok := d.GetPts(); ok {
					c.pts = pts
				}
			}
			for _, m := range r.Messages {
				p.deliver(m, false)
			}
			if p.gap != nil {
				p.gap(c.id)
			}
		}
		if final {
			return 0, nil
		}
	}
	return 0, nil
}

// findChannels scans the dialogs once for the followed channels' access
// hashes and current pts. Basic groups (not channels) are not polled:
// their updates come on the account's common sequence, which is pushed.
func findChannels(ctx context.Context, api *tg.Client, ids []int64) ([]*polledChannel, error) {
	want := make(map[int64]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var out []*polledChannel
	err := dialogs.NewQueryBuilder(api).GetDialogs().BatchSize(100).ForEach(ctx, func(_ context.Context, e dialogs.Elem) error {
		p, ok := e.Peer.(*tg.InputPeerChannel)
		if !ok || !want[p.ChannelID] {
			return nil
		}
		c := &polledChannel{id: p.ChannelID, hash: p.AccessHash}
		if ch, ok := e.Entities.Channel(p.ChannelID); ok {
			c.title = ch.Title
		}
		if d, ok := e.Dialog.(*tg.Dialog); ok {
			c.pts, _ = d.GetPts()
		}
		delete(want, p.ChannelID)
		out = append(out, c)
		if len(want) == 0 {
			return errFoundAll
		}
		return nil
	})
	if err == errFoundAll {
		err = nil
	}
	return out, err
}

var errFoundAll = fmt.Errorf("all channels found")

// pollInterval is the poll period now: TG_POLL_INTERVAL in market
// hours (08:45–15:35 IST, Mon–Fri), TG_POLL_IDLE outside them.
func (c Config) pollInterval(now time.Time) time.Duration {
	ist := now.In(istZone)
	if wd := ist.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return c.idle()
	}
	mins := ist.Hour()*60 + ist.Minute()
	if mins >= 8*60+45 && mins < 15*60+35 {
		return c.PollInterval
	}
	return c.idle()
}

func (c Config) idle() time.Duration {
	if c.PollIdle < c.PollInterval {
		return c.PollInterval
	}
	return c.PollIdle
}

var istZone = time.FixedZone("IST", 5*3600+1800)

// runPoller polls until ctx ends. Errors are logged and retried; a
// FLOOD_WAIT pauses polling for the time Telegram asks.
func (svc *Service) runPoller(ctx context.Context, api *tg.Client) {
	if svc.cfg.PollInterval <= 0 {
		log.Printf("[tgsignal] channel poll off (TG_POLL_INTERVAL=0): push updates only")
		return
	}
	var chans []*polledChannel
	for ctx.Err() == nil {
		var err error
		if chans, err = findChannels(ctx, api, svc.h.chats.ids()); err == nil {
			break
		}
		log.Printf("[tgsignal] ⚠️ channel poll: dialog scan: %v (retry in 30s)", err)
		if !sleepCtx(ctx, 30*time.Second) {
			return
		}
	}
	if len(chans) == 0 {
		log.Printf("[tgsignal] channel poll: none of %v is a channel in the dialogs; push updates only", svc.h.chats.ids())
		return
	}
	ids := make([]int64, len(chans))
	titles := make(map[int64]string, len(chans))
	for i, c := range chans {
		ids[i] = c.id
		if c.title != "" {
			titles[c.id] = c.title
		}
	}
	if svc.status != nil {
		svc.status.setTitles(titles)
	}
	log.Printf("[tgsignal] 🔁 channel poll on for %v: at most %.1f requests/s, channels with an open call every %s in market hours, others at least every %s; %s outside",
		ids, svc.cfg.PollRPS, svc.cfg.PollInterval, max(svc.cfg.PollInterval, svc.cfg.PollCold), svc.cfg.idle())
	p := &channelPoller{api: api, chans: chans, limit: 100, hot: svc.h.ctxs.hasOpen, gap: svc.h.pollGap,
		budget:  newPollBudget(svc.cfg.PollRPS, svc.cfg.pollInterval(time.Now()), svc.cfg.PollCold),
		deliver: func(m tg.MessageClass, edited bool) { svc.onPolled(m, edited) }}
	if svc.status != nil {
		svc.status.poller = p
	}
	pos := newPollPositions(svc)
	if svc.cfg.CatchUp {
		pos.resume(ctx, chans, time.Now())
	}
	var errMu sync.Mutex
	lastErr := time.Time{}
	var slow pollSlow
	lastSlow := time.Time{}
	for ctx.Err() == nil {
		now := time.Now()
		p.mu.Lock()
		p.budget.every = svc.cfg.pollInterval(now)
		tick := p.budget.tick()
		p.mu.Unlock()
		if c := p.pick(now); c != nil {
			// In flight on its own: a slow request does not hold up
			// the next tick's channel.
			go func() {
				wait, err := p.pollChannel(ctx, c)
				p.done(c, time.Now(), wait)
				if err == nil && svc.status != nil {
					svc.status.polled(time.Now())
				}
				if wait > 0 {
					log.Printf("[tgsignal] ⚠️ channel poll: FLOOD_WAIT %s on channel %d: paused, budget halved", wait, c.id)
				}
				errMu.Lock()
				defer errMu.Unlock()
				if err != nil && ctx.Err() == nil && time.Since(lastErr) > time.Minute {
					lastErr = time.Now()
					log.Printf("[tgsignal] ⚠️ channel poll: channel %d: %v", c.id, err)
				}
			}()
		}
		if now.Sub(lastSlow) >= 10*time.Second {
			lastSlow = now
			_, _, cold, _, _ := p.state()
			market := svc.cfg.pollInterval(now) == svc.cfg.PollInterval
			if msg := slow.check(cold, svc.cfg.MaxAge, market); msg != "" {
				log.Printf("[tgsignal] ⚠️ %s", msg)
				if svc.h.alert != nil {
					svc.h.alert(msg)
				}
			}
		}
		if svc.cfg.CatchUp {
			pos.save(ctx, p, now)
		}
		if !sleepCtx(ctx, tick) {
			return
		}
	}
}

// pollSlow reports, once per spell, that quiet channels are asked too
// rarely: a call only the poll finds comes near TG_MAX_AGE, after which it
// is not traded.
type pollSlow struct{ told bool }

func (s *pollSlow) check(cold, maxAge time.Duration, market bool) string {
	switch {
	case !market || cold <= maxAge/2:
		s.told = false
	case !s.told:
		s.told = true
		return fmt.Sprintf("Telegram: channels without an open call are read only every %s (a call older than %s is not traded): too many channels for TG_POLL_RPS, or a FLOOD_WAIT",
			cold.Round(time.Second), maxAge)
	}
	return ""
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Delivery source tracking: which path (push or poll) brought a message
// first, so the logs show what polling saves.
const (
	srcPush = "push"
	srcPoll = "poll"
)

type firstDelivery struct {
	src string
	at  time.Time
}

type deliveries struct {
	mu     sync.Mutex
	first  map[string]firstDelivery
	pruned time.Time
}

// note records a delivery. It returns the first delivery when this one
// is the second, from the other source (ok=false otherwise).
func (d *deliveries) note(key, src string, now time.Time) (firstDelivery, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.first == nil {
		d.first = make(map[string]firstDelivery)
	}
	if now.Sub(d.pruned) > time.Minute {
		d.pruned = now
		for k, f := range d.first {
			if now.Sub(f.at) > 30*time.Minute {
				delete(d.first, k)
			}
		}
	}
	f, seen := d.first[key]
	if !seen {
		d.first[key] = firstDelivery{src: src, at: now}
		return firstDelivery{}, false
	}
	if f.src == src || f.src == "" {
		return firstDelivery{}, false
	}
	d.first[key] = firstDelivery{at: f.at} // report once
	return f, true
}
