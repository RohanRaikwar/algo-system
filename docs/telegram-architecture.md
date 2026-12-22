# Telegram system architecture

How a Telegram message becomes a trade, and how that trade ends.

Visual version, works offline: [`telegram-architecture.html`](telegram-architecture.html) (open it in a browser).

This describes the code as of 2026-12-22 on `feat/tg-latency-edits`, including changes not committed yet (past check, `cmd:tgprepare`). It explains the structure and the flow. The full trading rules and every setting are in [`CLAUDE.md`](../CLAUDE.md); the dashboard screens are in [`telegram-tab-ui.md`](telegram-tab-ui.md).

Known weak points and proposed changes: [`telegram-architecture-improvements.md`](telegram-architecture-improvements.md).

Paths are relative to `backend/internal/` unless they start with another top-level folder. Defaults quoted here are the code's; an env file can override them.

## 1. Overview

Two processes do the work, and they talk only through Redis:

- **`tgsignal`** reads Telegram. It decides what each message means (a call, a follow-up to a call, or noise) and publishes the result. It never places an order.
- **`stratengine`** trades. It holds one strategy per channel, decides when to buy and sell, and reports each step back.

```mermaid
flowchart LR
    TG["Telegram channels"] -->|"push + poll"| SIG["tgsignal<br/>read, link, decide"]
    LLM["LLM / OCR / vision"] <--> SIG
    SIG --- J[("SQLite journal<br/>tgsignal.db")]
    SIG -->|"stream:tgevents"| R(("Redis"))
    R --> STRAT["stratengine<br/>one strategy per channel"]
    STRAT -->|"stream:tgoutcome"| R
    R -->|"outcomes"| SIG
    MD["mdengine<br/>option ticks"] --> R
    STRAT --> EX["orderexec"]
    EX -->|"real"| ANGEL["Angel One"]
    EX -->|"paper"| PAPER["simulated fill"]
    R --> GW["api_gateway"]
    GW --> UI["Dashboard"]
    UI -->|"channel settings"| GW
```

A call is identified everywhere by its **call key**, `<chat id>:<message id>` of the post that made the call. Follow-ups, outcomes, orders and the dashboard timeline all join on it.

## 2. Receiving messages

`tgsignal` logs in as a Telegram user. Each message can arrive two ways, and the first copy wins (`tgsignal/service.go`, `tgsignal/poll.go`):

| Source | How it works |
|---|---|
| Push | Telegram's update stream: new messages, edits, and deletes in channels |
| Poll | `getChannelDifference`, one channel per request, within a shared budget of 8 requests/s |

In market hours the poller asks channels with an open call every 1 s, and first. Other channels share the rest of the budget, at most every 2 s each. Polling covers channels only; basic groups rely on push.

`router.dispatch` then drops or records a message early when:

- its chat is not followed;
- it is older than `TG_MAX_AGE` (60 s), or is an edit of a post that is too old. One that says exit or cancel while a call it may be about is open is reported as `LATE_EXIT`: a note on each such call and an alert to the operator. It is not acted on, with one exception: a post that is only an exit, replies in the thread of a held call and was posted at most `TG_LATE_EXIT_MAX` (5 min) ago still sells. `stratengine` refuses it, with an alert, when it was posted before the trade began;
- the same text of the same message was already seen. Reactions arrive as edits with unchanged text, so this stops an "Exit" from acting twice.

## 3. Understanding a message

```mermaid
flowchart TD
    A["New message or edit"] --> F{"Completes a call<br/>split over posts?"}
    F -->|"yes"| J["Join the parts into one call"] --> P
    F -->|"no"| P{"Being read already?<br/>(it, or the post it replies to)"}
    P -->|"yes"| H["Hold until that read is done"] --> P
    P -->|"no"| E{"Edit of a known call?"}
    E -->|"yes"| ED["callEdited"]
    E -->|"no"| L{"Linked to a call, and<br/>not a call itself?"}
    L -->|"yes"| C["inContext<br/>follow-up path"]
    L -->|"no"| N{"Regex reads a full call?"}
    N -->|"yes"| NC["New call path"]
    N -->|"no"| W{"Worth an LLM read?"}
    W -->|"yes"| LL["LLM read"]
    W -->|"no"| S["SKIPPED"]
```

Each call and each chat has its own mailbox, so messages about one call run in order and never wait on another call. A mailbox never blocks on the LLM: the read runs elsewhere and its result comes back as a new item (`tgsignal/router.go`, `tgsignal/tradectx.go`).

### 3.1 Calls split over posts, and screenshots

Some callers post the contract, the price and the levels separately. Parts from one chat within `TG_FRAGMENT_WINDOW` (2 min) are joined when they contain exactly one contract and a text that says BUY with a price (`tgsignal/fragments.go`).

A screenshot can only supply the contract half of such a call. It is downloaded only when a matching call text exists. Local OCR reads it first; the vision model is asked only when OCR finds no contract, up to 40 times per chat per day (`tgsignal/image.go`, `ocr.go`, `vision.go`).

### 3.2 New calls

The regex parser reads the call, and default stop and targets fill in what the caller left out (`tgsignal/parser.go`, `defaultsl.go`). What happens next depends on the channel:

| | Wait for the caller (default) | Buy on price |
|---|---|---|
| Function | `armFirst` | `verifyFirst` |
| Order of work | Publish at once, then the LLM checks | The LLM checks, then publish |
| Why | The call buys only after the caller's "Active", so there is time to check | The first tick at the entry buys, so the check must come first |
| LLM disagrees | Call cancelled, unless already confirmed | Call never published |
| LLM fails | Call kept | Call published on the regex read |
| LLM found a better stop or targets | Sent as `move_sl` / `set_targets` | Put into the call before publishing |

While a wait-for-Active call is unchecked, an "Active" from the caller is held and sent once the check passes or the LLM fails.

During a buy-on-price check, `tgsignal` also sends `cmd:tgprepare`, so `stratengine` starts streaming the contract and loads its past candles in the meantime. This arms nothing.

If the regex cannot read the call, the LLM may still produce one, but only with high confidence (`decide` in `tgsignal/handler.go`).

### 3.3 Linking a follow-up to its call

`tgsignal` keeps a trade context per call: its messages, the caller's prices, and its state from `stratengine`'s outcomes. A message is linked in this order:

| Link | When | May act on a local read? |
|---|---|---|
| `reply` | It replies to the call or to a message already linked to it | Yes |
| `latest` | No reply, and the chat has one open call | Mostly; some rules need a reply |
| `scored` | No reply, several open calls, and the post picks one: it names the contract, is an "Active" only one call waits for, or gives a fitting price | Mostly; some rules need a reply |
| `guess` | No reply, several open calls, nothing picks one | No. The LLM must confirm it is about that call |

A guessed post that looks like an exit but cannot be tied to a call is reported as `AMBIGUOUS_EXIT`: a note on every open call and an alert to the operator. It is not acted on.

### 3.4 Reading a follow-up

Local rules come first because they add no LLM delay: whole-message regexes, plus the lexicon of English and romanised Hindi phrases (`tgsignal/lexread.go`, `tgsignal/lexicon/`). They cover a price post, "Active", "wait for price", exit, stop to cost, stop to a price, new entry, new targets, and cancel.

- Most local actions are sent at once and audited by the LLM afterwards. A different reading is logged as `AUDIT_DISAGREE`; the action is not undone.
- Anything the local rules do not recognise goes to the LLM together with the trade context.
- An exit on a call not bought yet is sent as `cancel`.
- Once a call was bought and sold, only the caller's own words or price can buy it again, never the LLM's reading alone.

## 4. LLM scheduler and self-learning

All reads go through one priority queue (`tgsignal/llmsched.go`). An optional faster model can read follow-ups first and pass uncertain ones to the main queue.

| Priority | Read | Timeout per attempt |
|---|---|---|
| 1 `exit` | Message on a held call | 4 s |
| 2 `confirm` | Message on a waiting call | 4 s |
| 3 `verify` | Check of a regex call | 6 s |
| 4 `new` | Possible call the regex cannot read | 8 s |
| 5 `audit` | Check of a local action | 20 s |
| 6 `noise` | Other chat | 20 s |

- **Failover:** a failed or malformed reply sends the job back to the queue for another provider, preferring a different model.
- **Hedging:** an `exit`, `confirm` or `verify` read still unanswered after 800 ms also goes to a second provider. The first valid reply wins.
- **Health:** a provider with too many bad replies is skipped for 2 min. Outages open its circuit breaker.
- **Daily budget:** noise reads stop using a provider past 80 % of its daily tokens, which keeps the rest for trades.

**Learning** (`tgsignal/lexlearn.go`): when the LLM reads the same short phrase as the same action at least 5 times on 2 different days, with no contrary reading, the phrase joins the local rules. Every later use is audited. One disagreement removes it for good and alerts the operator. The dashboard can also reject or reset a phrase.

## 5. Redis contract

All names are constants in `model/channels.go`.

**Trade flow**

| Name | Type | Writer → reader | Carries |
|---|---|---|---|
| `stream:tgevents` | Stream | tgsignal → stratengine | Calls and follow-ups in the order they were sent (`TGEvent`) |
| `stream:tgevents:last` | Key | stratengine | Last event applied |
| `tgsignal:pollpos` | Hash | tgsignal | How far each Telegram channel was read |
| `stream:tgsignal` | Stream | tgsignal → stratengine | Calls (`TGSignal`); read only with `STRAT_TG_EVENTS=off` |
| `stream:tgfollowup` | Stream | tgsignal → stratengine | Follow-ups (`TGFollowUp`); read only with `STRAT_TG_EVENTS=off` |
| `stream:tgsignal:last`, `stream:tgfollowup:last` | Key | stratengine | Last stream entry applied |
| `stream:tgoutcome:last` | Key | tgsignal | Last outcome applied |
| `cmd:tgprepare` | Pub/sub | tgsignal → stratengine | A call still being checked |
| `stream:tgoutcome` | Stream | stratengine → tgsignal | What happened to a call (`TGOutcome`), in order |
| `cmd:tgsignal:outcome` | Pub/sub | stratengine → push notifications in the gateway | The same outcomes |
| `cmd:subscribe_token` | Pub/sub | stratengine → mdengine | Start or stop an option's ticks |

The streams' older pub/sub versions, `cmd:tgsignal` and `cmd:tgfollowup`, are still published for one release, but `stratengine` reads only the streams.

**Saved trade state** (stratengine)

| Key | Holds |
|---|---|
| `tgsignal:arms[:<strategy>]` | Calls waiting to be bought |
| `tgsignal:position[:<strategy>]` | The open trade, kept until the executor has closed it |
| `tgsignal:pendingexits` | Callers' exits whose position is not closed yet |
| `tgsignal:nextday` | Calls parked for the next session |

**Dashboard and settings**

| Name | Writer | Holds |
|---|---|---|
| `tgsignal:status` | tgsignal | Health; expires after 60 s, so a missing key means it is not running |
| `tgsignal:messages`, `tgsignal:messages:<chat>` | tgsignal | Last 100 messages; each group's trade messages for 7 days |
| `tgsignal:outcomes`, `tgsignal:timeline` | tgsignal | Each call's events |
| `tgsignal:channels` + `cmd:tgchannels` | gateway; tgsignal on restore | Followed channels and their settings |
| `tgsignal:dialogs` | tgsignal | Joined channels, for the "add" picker |
| `tgsignal:lexlearn` + `cmd:tglexlearn` | tgsignal; gateway sends commands | Learnt phrases |

## 6. Life of a call in stratengine

A typical trade on a wait-for-Active channel:

```mermaid
sequenceDiagram
    participant C as Caller
    participant T as tgsignal
    participant S as stratengine
    participant X as orderexec
    C->>T: "BUY NIFTY 26000 CE above 200 SL 180"
    T->>S: call (stream:tgevents)
    S-->>T: ARMED
    Note over T: LLM check agrees
    C->>T: "Active"
    T->>S: activate (stream:tgevents)
    S->>X: BUY, LIMIT at entry + cap
    S-->>T: ACTIVE, ENTERED
    X-->>S: fill
    S-->>T: FILLED
    Note over S: stop trails up with the premium
    alt target or stop reached
        S->>X: SELL
    else caller says exit
        C->>T: "Exit"
        T->>S: exit
        S->>X: SELL
    end
    S-->>T: EXIT
```

Before arming, `armTGSignal` (`stratengine/tgsignal.go`) refuses a call that is invalid, comes from a paused channel, is over 2 min old, arrives with the market closed, has no contract, or is far from the market price. A next-day (BTST) call is parked until 09:15 of the next session if the channel allows BTST, and refused otherwise. A caller's cancel or exit before then removes the parked call (`DROPPED`), and it never arms.

```mermaid
stateDiagram-v2
    [*] --> Refused: REFUSED
    [*] --> Parked: PARKED (BTST)
    [*] --> Waiting: ARMED
    Parked --> Waiting: next session opens
    Parked --> Refused: expired or refused
    Parked --> Dropped: caller cancels
    Waiting --> Dropped: DROPPED
    Waiting --> OrderOut: ENTERED
    OrderOut --> NotFilled: ENTRY_REFUSED
    OrderOut --> Held: FILLED
    Held --> Closed: EXIT
    Closed --> Waiting: ARMED again
    Refused --> [*]
    Dropped --> [*]
    NotFilled --> [*]
    Closed --> [*]
```

Events that keep a call in its state are left out of the diagram: `REPLACED` and `ENTRY_MODIFIED` while waiting; `SL_RAISED`, `TARGETS_SET` and `PARTIAL_EXIT` while held. If the caller changes the contract or entry while the buy order is still unfilled, the order is cancelled and the call goes back to waiting (`REPLACED`).

Rules that shape this (`strategy/telegram_signal.go`):

- **One trade per channel.** Several calls can wait, but entering one drops the others, and a new call is refused while a trade is open. Channels do not block each other.
- **What triggers the buy.** By default only the caller's confirmation: "Active", or a price post at or above the entry. On a buy-on-price channel, the price or the caller, whichever comes first.
- **Waiting is limited.** A call not bought within `STRAT_TG_ARM_MIN` (30 min) is dropped, and so is one the caller cancels. Touching the stop before entry is only reported (`AT_STOP_WAITING`).
- **Second chance.** A buy-on-price trade that stops out before the caller confirmed is armed again, once, to wait for the caller's Active.
- **Past check.** The option's recent one-minute candles are reported as `PAST_CHECK` or `PAST_FALLING`. This is a warning only and never delays or stops a buy.

### Follow-up actions

| Action | Call waiting | Trade held |
|---|---|---|
| `activate` | Buys, or drops the call if the premium is already above the cap (buy on price: waits at the limit instead) | Marks a buy-on-price trade as confirmed; otherwise ignored |
| `exit`, `sl_hit`, `target_hit`, `cancel` | Drops the call | Sells |
| `move_sl` | Raises the stop, below the entry | Raises the stop, below the premium; never lowers it |
| `set_targets` | Replaces the targets | Replaces the targets |
| `modify_entry` | Moves entry, stop and default targets together | Ignored |
| `wait_price` | Waits for the caller's Active | Sells an unconfirmed buy-on-price trade, then waits for Active; otherwise ignored |

## 7. Orders and exits

**Real or paper.** Every order takes the paper path unless all three hold: the strategy is in `STRAT_LIVE_STRATEGIES`, live orders are on, and the broker session is healthy (`orderexec/executor.go`). Each channel is its own strategy, so channels go live one at a time.

**Entry** (`orderexec/resting.go`). With a cap set, the buy is one limit order at entry + cap (NIFTY 5 points, SENSEX and BANKNIFTY 10) and is never raised above it. On a confirmation it is a plain limit order. On a price trigger with the premium below the entry, it is a stop-limit the exchange fires itself. If it has not filled when the call's window ends, it is cancelled.

**Stop and target.** The strategy watches option ticks and sells at whichever comes first. Its stop only moves up, to the higher of:

- the **ladder**: at T1 the stop moves to our entry, at T2 to T1, and so on;
- the **trail**: the stop follows the best premium at the trade's original risk distance, and more closely once past breakeven.

The one exception is around the buy itself: buying below the call's entry moves the stop down with it, to keep the same risk. By default the whole position sells at T1.

**At the exchange** (`orderexec/protection.go`, `orderexec/levels.go`). By default a real position has one resting stop order, moved as the strategy's stop rises. Angel One has no OCO orders, so near the target that same order is switched to a limit sell at the target, and back if the price retreats.

**End of day.** At 15:29:30 IST all open trades are sold and all waiting calls dropped (`stratengine/lifecycle.go`).

## 8. Dashboard and channel management

| Endpoint | Use |
|---|---|
| `GET /api/telegram` | Status, recent messages, summary per group |
| `GET /api/telegram?chat=<id>` | One group's 7-day history |
| `GET`/`POST /api/telegram/channels` | Read or replace the followed channels |
| `GET`/`POST /api/telegram/lexlearn` | Read learnt phrases; reject or reset one |

When `TG_ADMIN_PIN` is set, every API request needs a dashboard login. Without it the dashboard is open, but these two `POST` endpoints are turned off (`gateway/auth.go`, `gateway/tg_channels.go`).

Settings per channel (`model.TGChannel`): strategy name, wait for Active, buy on price, entry cap, trail off, paused, BTST. An edit is saved to Redis and announced, and both services apply it without a restart. A paused channel takes no new calls but still gets follow-ups. A removed channel is no longer followed, so its caller's exits are not read; the strategy keeps running, so an open trade still has its stop.

With MEGA credentials, the channel list and the learnt phrases are backed up there and restored when Redis starts empty, for example on a new VM (`tgsignal/channelbackup.go`).

## 9. When something fails

| Failure | What happens |
|---|---|
| `stratengine` restarts | It continues the event stream from the last entry applied, so a cancel is always read after its call, and restores the open trade and waiting calls. Calls over 2 min old are refused. Follow-ups that end a call (`exit`, `sl_hit`, `target_hit`, `cancel`) apply all day; others over 2 min old are ignored. |
| `stratengine` stops with an exit not finished | A caller's exit is in `tgsignal:pendingexits` and is sent again (same day, market open, same purchase). For any other exit the restored trade meets its stop or target again. Before the first new SELL of a restored real position the executor reads the order book and positions, and follows or books an earlier SELL instead of selling twice. |
| `tgsignal` restarts | Trade contexts of every followed channel are rebuilt from today's journal (parked calls: the last 3 days), before its first message is read. A channel added later gets its contexts the same way. The channel poll goes on from its saved position, so posts of the downtime (up to 3 days) are fetched: those over 60 s old are only journaled, and exits among them follow the late-exit rules. If the gap is too long for Telegram to replay and a call is open, the operator is alerted. |
| `tgsignal` is down | Open trades keep their stop, target and trail; no caller follow-ups arrive. Outcomes sent meanwhile wait in their stream and are applied at the next start, before the calls are reopened. |
| Redis unreachable when publishing | The message waits in `tgsignal`'s outbox and is retried every second, in order: follow-ups that end a call until the end of the day, others for 2 min. The operator is alerted when such a follow-up is delayed, and when any message is given up (`PUBLISH_LOST`). The outbox is in memory, so a `tgsignal` restart before Redis returns loses it. |
| All LLM providers fail | Regex calls are kept (`LLM_DOWN_KEPT`) and local rules keep working. Messages only the LLM can read are not acted on. |
| Telegram `FLOOD_WAIT` | Polling pauses for the time asked and its budget halves, then recovers slowly. Push continues. |
| Exit that arrives over 60 s late | A clear exit replying to a held call sells up to 5 min after it was posted (`TG_LATE_EXIT_MAX`). Any other is reported as `LATE_EXIT` with an operator alert; nothing is sold. |
| Exit that fits no single call | Reported as `AMBIGUOUS_EXIT` with an operator alert; nothing is sold. |

## 10. Code map

| Concern | Where |
|---|---|
| Process entry | `backend/cmd/tgsignal/main.go`, `backend/cmd/stratengine/main.go` |
| Telegram connection, publishing, outcomes | `tgsignal/service.go`, `tgsignal/outbox.go`, `tgsignal/poll.go` |
| Routing, edits, follow-ups | `tgsignal/router.go` |
| Regex and LLM decision | `tgsignal/parser.go`, `tgsignal/handler.go`, `tgsignal/llm.go` |
| Linking and call state | `tgsignal/tradectx.go`, `tgsignal/ambiguous.go` |
| Split posts and screenshots | `tgsignal/fragments.go`, `tgsignal/image.go` |
| Phrases and learning | `tgsignal/lexicon/`, `tgsignal/lexread.go`, `tgsignal/lexlearn.go` |
| LLM scheduling | `tgsignal/llmsched.go` |
| Review journal | `tgsignal/journal.go` |
| Call intake, contracts, outcomes | `stratengine/tgsignal.go`, `stratengine/tg_underlyings.go` |
| Channels, next-day calls, past check | `stratengine/tgchannels.go`, `stratengine/tg_nextday.go`, `stratengine/tg_pastcheck.go` |
| Trading rules | `strategy/telegram_signal.go` |
| Orders | `orderexec/` |
| Dashboard API | `gateway/telegram.go`, `gateway/tg_channels.go`, `gateway/tg_lexlearn.go` |
| Dashboard UI | `frontend/src/components/telegram/` |
