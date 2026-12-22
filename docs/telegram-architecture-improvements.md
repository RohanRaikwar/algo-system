# Telegram system: proposed architecture improvements

**Status:** proposal, 2026-12-22. Phases 0–2 are built (see [section 6](#6-roadmap)); phases 3 and 4 are not. The findings below describe the code before phase 0.

How the system works today is in [`telegram-architecture.md`](telegram-architecture.md). This document covers what to change, why, and in what order.

Paths are relative to `backend/internal/` unless they start with another top-level folder. Line numbers are from the `feat/tg-latency-edits` working tree, including uncommitted changes.

## 1. Summary

Keep the current split: `tgsignal` reads Telegram, `stratengine` trades, and Redis connects them. A rewrite is not needed.

The weak points are the **handoffs** between the two. A restart or outage at the wrong moment can lose a caller's exit, or apply a cancel before the call it cancels. Normal running is mostly unaffected.

Recommended order:

1. Make the handoffs safe (phases 0–2).
2. Keep each call's state in one place (phase 3).
3. Split the large files (phase 4).

Phase 0 is small and worth doing whatever is decided about the rest. Three decisions are needed from the team before phases 1 and 2: see [section 8](#8-decisions-needed).

**Confidence:** the findings come from reading the code. F5 was reproduced by a test in phase 0. In phase 1 a test also showed a restored real position being sold twice when its SELL had gone out but could not be saved. F1 and F2 have not been reproduced. How often they happen in production has not been measured. Each phase starts with a test that reproduces its finding.

## 2. What works and should stay

- Local rules act first, and the LLM checks afterwards, so clear exits do not wait for a model.
- Each channel is its own strategy with one trade at a time, so channels do not block each other.
- A real position has a resting stop at the exchange, which works even when our processes are down.
- Calls and follow-ups already use Redis Streams, and `tgsignal` retries them when Redis is away.
- LLM reads have priorities, failover and hedging.
- Real buys are recorded before they are sent, so a replayed buy is not sent twice.
- Three separate conditions must hold before real money moves.

## 3. Findings

| # | Finding | Worst result | Priority |
|---|---|---|---|
| [F1](#f1-late-and-missed-exits-are-lost-silently) | Late and missed exits are lost silently | Trade held after the caller got out | High |
| [F2](#f2-a-follow-up-can-be-applied-before-its-call) | A follow-up can be applied before its call | A cancelled call is bought | High |
| [F3](#f3-outcomes-can-be-lost) | Outcomes can be lost | Later posts are not linked to their call | High |
| [F4](#f4-an-exit-is-marked-done-before-it-is-recorded) | An exit is marked done before it is recorded | Exit lost in a crash | High |
| [F5](#f5-position-saves-can-overwrite-each-other) | Position saves can overwrite each other | Older stop restored after a restart | Medium |
| [F6](#f6-call-state-is-kept-in-several-places) | Call state is kept in several places | The two services disagree about a call | Medium |
| [F7](#f7-large-files-and-many-settings) | Large files and many settings | Changes are slow and risky | Low |
| [F8](#f8-redis-persistence-is-not-set-on-the-vm) | Redis persistence is not set on the VM | Recent messages and state lost in a VM crash | Check now |

For F1–F4, a trade that is still held keeps its stop, target and trail. The loss is the caller's instruction, not all protection.

### F1. Late and missed exits are lost silently

- `router.dispatch` marks any message older than `TG_MAX_AGE` (60 s) as `OLD` and stops there, whatever it says (`tgsignal/router.go:114`). There is no operator alert.
- After a restart, polling starts from each channel's current position (`findChannels`, `tgsignal/poll.go:263`), and the push client is given no stored position either (`tgsignal/service.go:256`). Messages posted while `tgsignal` was down are not fetched by the poller.

**Example:** `tgsignal` is down from 11:00 to 11:03. The caller posts "Exit" at 11:01. We never act on it, and nobody is told.

`stratengine` already accepts a late exit all day (`stratengine/tgsignal.go:155`), but `tgsignal` drops it first.

### F2. A follow-up can be applied before its call

Calls and follow-ups are in separate streams, read by separate goroutines (`stratengine/tgsignal.go:33` and `:85`). Nothing keeps the order between them.

**Example:** `stratengine` restarts. A call and its cancel are both waiting. The cancel is read first, matches nothing, and is reported as ignored. Then the call is read and armed.

- On a buy-on-price channel, that cancelled call can now buy.
- On a wait-for-Active channel, it still needs an "Active". There the opposite can happen: an early "Active" is ignored and the trade is missed.

This needs the call to be under 2 minutes old, because older calls are refused.

### F3. Outcomes can be lost

`stratengine` reports `ARMED`, `FILLED`, `EXIT` and the rest over pub/sub (`stratengine/tgsignal.go:441`), which keeps nothing for a reader that is away. Strategy events are also each published from their own goroutine (`:461`), so they can arrive out of order. `tgsignal` corrects for part of this using timestamps.

**Example:** `tgsignal` restarts just after publishing a call and misses `ARMED`. It rebuilds open calls from the journal, and skips a call with no live event (`reopen`, `tgsignal/tradectx.go:867`). A later "Exit" posted without a reply then has no open call to link to.

A missed `EXIT` has the reverse effect: a finished call still looks open and can attract posts meant for another.

### F4. An exit is marked done before it is recorded

A caller's exit goes into an in-memory queue (`stratengine/tgsignal.go:123`), and the stream position is then saved (`:260`). The order itself runs later, after two in-memory queues.

**Example:** `stratengine` stops in between. On restart the stream continues after the exit, and the trade is restored as still open. The caller's exit is gone.

The window is short, but it can be hit by any restart, including a deploy in market hours.

### F5. Position saves can overwrite each other

`saveTGPosition` reads the position and then writes it to Redis (`stratengine/tgsignal.go:639`). It is called from several goroutines with no lock across the two steps. `saveTGArms` has such a lock (`:666`).

**Example:** two saves overlap and the older one lands last. Until the next save, Redis holds the old stop, and a restart restores it. A real position's exchange stop is not lowered by this.

### F6. Call state is kept in several places

The same call is tracked by `tradeCtx` in `tgsignal`, by `TGArm` and `TGPosition` in `stratengine`, and as text in the journal. Meaning is also carried in display text:

- `tgsignal` gets the arm window by matching `waits 90m` in the detail (`tgsignal/tradectx.go:547`).
- The dashboard decides "Closed at target" or "Stopped out" by matching the exit reason (`frontend/src/components/telegram/groups.ts:113`).

Rewording a message can therefore change behaviour.

### F7. Large files and many settings

| File | Lines |
|---|---|
| `strategy/telegram_signal.go` | 1525 |
| `tgsignal/router.go` | 1380 |
| `stratengine/tgsignal.go` | 1020 |
| `tgsignal/tradectx.go` | 983 |

Each mixes several jobs. The code also names 70 `TG_*` and `STRAT_TG_*` variables, so it is hard to know which combinations are tested.

### F8. Redis persistence is not set on the VM

`docker-compose.yml:13` turns on Redis's append-only file. The VM scripts install the distribution's Redis and change no settings (`deploy/backend/setup.sh:16`, `deploy/deploy-production.sh:87`). If the VM runs on package defaults, a crash could lose the changes since the last snapshot: calls, follow-ups, saved positions and stream positions.

The live server was not checked. To check it:

```bash
redis-cli CONFIG GET appendonly
redis-cli CONFIG GET save
redis-cli INFO persistence
```

## 4. Target design

```mermaid
flowchart LR
    TG["Telegram"] -->|"push, poll, catch-up"| SIG["tgsignal<br/>read, link, decide"]
    POS[("Saved position<br/>per channel")] --- SIG
    SIG -->|"calls + follow-ups,<br/>one ordered stream"| IN(("Redis<br/>events"))
    IN --> STRAT["stratengine<br/>owns call state"]
    STRAT --- PEND[("Pending exits<br/>+ position")]
    STRAT -->|"typed outcomes,<br/>in order"| OUT(("Redis<br/>outcomes"))
    OUT --> SIG
    STRAT --> EX["orderexec"]
```

### 4.1 One ordered event stream (F2)

Calls and follow-ups share one stream, so a cancel is always read after its call. Each entry has a version, a type, the message's key and the payload.

**Trade-off:** an exit now waits behind any call ahead of it. Handling a call makes no broker request, so this should be short, but it must be measured. If it is not, use one worker per channel. The saved position may then only move past entries that every worker has finished.

### 4.2 Durable, typed outcomes (F3, part of F6)

One publisher writes outcomes to a stream in order, and `tgsignal` continues from the last one it applied. Facts that code needs become fields: when the arm window ends, and why a trade closed. The detail text is then only for people.

Phone notifications (`push/service.go`) can stay on pub/sub, where a missed one does no harm to a trade.

### 4.3 Catch-up after downtime (F1)

`tgsignal` saves each channel's Telegram position after its messages are journaled, and resumes from there. If Telegram says the gap is too long to replay, the operator is alerted.

Late messages follow strict rules:

| Late message | Action |
|---|---|
| New call, "Active", price post | Journal only. A late message never opens or confirms a trade. |
| Clear exit, in reply to the call's thread, sent after the current trade began | Act on it, if the team agrees (decision 1) |
| Any other post that looks like an exit | Alert the operator |

"Clear" means the local rules read the whole message as an exit, with no LLM. Checking the send time stops an old exit from closing a trade that was entered again later.

### 4.4 Recorded exits (F4)

Before an exit is queued, one Redis transaction saves the pending exit and the new stream position. The pending exit is removed when the position closes.

On restart, a pending exit is sent again only if the position is still held. For a real position, **the broker's order book must be checked first**: the earlier sell may have gone out before the crash, and a blind resend could sell twice.

Two rules do not change:

- **Exits are never blocked.** If Redis does not take the transaction, the exit is still sent.
- **Buys are never replayed** by this mechanism.

### 4.5 Ordered position saves (F5)

Give `saveTGPosition` the same lock as `saveTGArms`, held across the read and the write. A lock per strategy avoids one channel waiting for another.

### 4.6 One call state machine (F6)

A small package with no I/O defines the states, the events and the allowed moves between them. `stratengine` owns the state. `tgsignal` builds a read-only copy from outcomes using the same package, so both follow the same rules.

`tgsignal` keeps what only it knows: linked messages, the caller's prices, and confirmations waiting for the LLM check.

## 5. Alternatives considered

| Option | For | Against |
|---|---|---|
| Handoffs only (phases 0–2) | Closes the exit and ordering risks with the least change | Call state stays spread out |
| **Handoffs, then state (phases 0–4)** | Also removes the cause of future mismatches | More change to live trading code |
| Full event sourcing | Complete replay and audit | Largest migration; the order journal and message journal already cover most audit needs |

The second is recommended, with a stop point after phase 2. Phases 3 and 4 should go ahead only if state mismatches or slow changes are still a real cost.

## 6. Roadmap

Each phase ships on its own.

| Phase | Work | Closes | Rollback |
|---|---|---|---|
| **0. Quick fixes** | Alert on late messages that look like exits; lock position saves; check and set Redis persistence; add the metrics below | F5, F8, part of F1 | Revert the change |
| **1. Safe exits and outcomes** | Pending exits; outcome stream with typed fields | F3, F4 | Pub/sub outcomes stay for one release |
| **2. Order and catch-up** | Single event stream; saved channel positions; late-message rules | F1, F2 | Switch back to the old streams; turn catch-up off |
| **3. One call state** | Shared state machine, first run beside the current logic and only compared | F6 | Keep using the current logic |
| **4. Smaller units** | Split the large files by job; group settings and remove unused ones | F7 | Revert; no behaviour change |

**Built in phase 0:**

- `LATE_EXIT`: a late exit or cancel alerts the operator when a call it may be about is open (`tgsignal/lateexit.go`). Posts made while `tgsignal` was stopped are still never fetched; that needs phase 2.
- One save lock per strategy (`saveTGPosition`).
- `deploy/backend/redis-persistence.sh` turns on the append-only file, and every VM setup and deploy runs it. It takes effect on the server at the next deploy.
- Metrics: late exits per day, and the delay of outcomes, on the dashboard. The delay of calls and follow-ups was already measured (`orderpath_stage_ms`, stage `tg_publish_to_engine`). Pending exits and state differences can only be measured once phases 1 and 3 create them.

**Built in phase 1:**

- Pending exits (`stratengine/tg_pendingexit.go`). This differs from section 4.4: the exit is sent first and recorded right after, not in one transaction with the stream position, so Redis never delays it. A crash in between leaves the follow-up unread, and it is applied again.
- The saved trade stays in Redis until the executor has closed the position. Before, it was removed when the exit was queued, so a crash then left a position with no strategy watching it.
- `orderexec/restored_exit.go`: the first new SELL of a restored real position checks the order book and positions first. If they cannot be read, the exit is retried, not sent blind.
- `stream:tgoutcome`, written in order by one goroutine and retried while Redis is away, with `arm_until` and `exit_kind` as fields. `tgsignal` applies the outcomes of its downtime before it reopens calls.
- An alert when a caller's exit is not done after 3 minutes.

Not covered: outcomes still waiting in memory when `stratengine` is killed while Redis is away, and an edit of a call whose entry order was still resting at the moment of a crash (the old order is restored and managed, the edit is lost).

**Deploying phase 1:** restart `stratengine` and `tgsignal` together, with the market closed. The new `tgsignal` reads outcomes only from the stream, which the old `stratengine` does not write.

**Built in phase 2:**

- `stream:tgevents` carries calls and follow-ups together (`model.TGEvent`, `stratengine/tg_events.go`). The two older streams are still written. `STRAT_TG_EVENTS=off` and a restart of `stratengine` switch back; either reader starts where the other stopped.
- `tgsignal:pollpos` keeps how far each channel was read, saved only once the messages up to there are handled (`tgsignal/pollpos.go`). A restart fetches the rest, at most 3 days back. `TG_CATCHUP=off` turns it off.
- A clear late exit sells (`lateExitSell`): the whole post is an exit by the built-in rules, it is not an edit, it replies in the thread of a held call, and it was posted at most `TG_LATE_EXIT_MAX` (5 min) ago. `stratengine` checks that it was posted after the trade began. Everything else alerts.

Not covered: a stop move, new targets or "Active" posted during a downtime is journaled and not applied. Catch-up needs the channel poll, so basic groups are not caught up.

**Deploying phase 2:** restart `stratengine` and `tgsignal` together, with the market closed. The new `stratengine` reads only the new stream, which the old `tgsignal` does not write. Before going back to a build without phase 2, set `STRAT_TG_EVENTS=off` and restart `stratengine` once, so the older streams' positions are brought up to date.

**Built in phase 3 (compare only, nothing trades on it):**

- `internal/tgcall`: the states of one call (parked, waiting, confirmed, buying, held, closed) and the allowed moves between them, with no I/O.
- `tgsignal` feeds it the outcomes it already applies and compares after each one, and again when a restart reopens calls (`tgsignal/stateshadow.go`).
- `stratengine` feeds it the outcomes it reports, and every 10 s compares it with the strategies' waiting calls and trades. A difference counts when two passes in a row see it (`stratengine/tg_stateshadow.go`).
- Each difference is logged once ("call state differs"), kept in the Redis list `tgsignal:statediffs` (last 500), and counted on the Telegram card.
- `go run ./cmd/tools/tgstatereplay -db FILE` replays a journal. The journals of 4 to 10 December (75 calls) show no difference, but no call in them was sold and armed again.

Fixed after the comparison found them:

- An edit of a waiting call changes that call, as the caller asked. A paused channel, an edit read late or a post older than 30 min no longer refuses it. An edit that cannot be traded (no such contract, a price far from the market, market closed) drops the call with an operator alert, because its old levels are no longer the caller's. Before, the old call stayed armed and could still buy.
- An edit of a held call that cannot be used is `EDIT_IGNORED`, not `REFUSED`, so `tgsignal` keeps following the trade.

- A call sold and armed again is reopened after a restart (`reopen` follows the events in order), so the caller's later "Active" or price still reaches it.
- A waiting call whose contract a newer call names ends with the event `SUPERSEDED` and is set aside (`strategy/telegram_superseded.go`). Only the caller's own "Active" or price, as a reply to it within its arm window, brings it back; the newer waiting call is then set aside in turn. It survives a restart of either service (`tgsignal:superseded:<strategy>`).

**Before anything trades on the shared state:** run it for some trading days, and explain every difference. Then switch `tgsignal` first and `stratengine` second.

Phase 1 comes before phase 2 because catch-up needs to know which calls are really open, and that depends on reliable outcomes.

**Switching streams in phase 2:** do it with the market closed. `tgsignal` writes both the old and the new streams, and a setting picks the one `stratengine` reads. Only one may be applied at a time. Before switching either way, set the reader's start position so that old entries are not applied again.

**Suggested split in phase 4:**

- `router.go`: message intake, new calls, call edits, follow-ups
- `telegram_signal.go`: waiting calls, entry, stops and trail, targets and exits

## 7. Tests and measures

**Tests**

| Finding | Test |
|---|---|
| F1 | Deliver an exit 61 s late, and one posted during downtime. Expect an action or an alert, never silence. |
| F2 | Queue a call and its cancel, then start `stratengine`. Expect no buy, on every run. |
| F3 | Stop `tgsignal`, publish outcomes, start it. Expect the call open and linked. |
| F4 | Stop `stratengine` at each step between reading an exit and closing the position. Expect exactly one sell. |
| F5 | Run overlapping saves under `go test -race`. Expect the newest stop in Redis. |

Existing pieces to reuse: the throwaway Redis servers in `drills/redis_helpers_test.go` and `stratengine/tg_nextday_test.go`, the fake broker in `orderexec/fakebroker_test.go`, and `go run ./cmd/tools/tglinkreplay` to check that posts still link to the same calls.

**Metrics**

- Late exits: seen, acted on, alerted
- Delay from publish to applied, for events and outcomes
- Pending exits, and the age of the oldest
- Calls whose state differs between the two services

Pending exits and state differences should normally be zero, so both can raise alerts.

## 8. Decisions needed

1. **Should a clear late exit sell automatically, or only alert?**
   Decided: sell. Built in phase 2.
2. **How late may an exit be and still sell?**
   Decided: a short limit; after it the operator closes by hand. Set to 5 minutes (`TG_LATE_EXIT_MAX`).
3. **How much Redis data may a VM crash lose?**
   Recommended: about one second, using the append-only file with `appendfsync everysec`. Losing nothing needs a disk sync on every write, which would slow the live price path.
