# Telegram tab: groups → trades (for review)

Status: built on branch `feat/tg-latency-edits`, not committed, not yet seen in a browser.

## 1. Flow

1. **Groups**: the Telegram tab opens on the list of groups we follow, like a messaging app's chat list.
2. **Group screen**: tap a group to see the trades (calls) from that group. The URL is `/telegram/<chatId>`, so the phone back button returns to the list.
3. **Trade**: tap a trade to open it. It shows:
   - the call message and its edits,
   - the context messages linked to the call (caller follow-ups, price posts, chatter),
   - the LLM status of every message (translation and check),
   - the events of the trade, with IST times to the millisecond.

Messages from the group that are not a call and not linked to one are behind an "Other messages" switch.

## 2. Screen 1: groups

Phone (390 px):

```
┌──────────────────────────────────┐
│ ● Telegram             ☀  🔔     │ ← app bar
├──────────────────────────────────┤
│ ✈ Live · 🤖 LLM · 2 queued  4s ▾ │ ← status strip; tap: status cards + today's counts
│ GROUPS                           │
│ ┌──────────────────────────────┐ │
│ │ (TC) TCI Calls      10:30:07 >│ │
│ │      Buy Nifty PE 25800, en…  │ │ ← last message (English if read)
│ │      2 trades today ● 1 open  │ │
│ ├──────────────────────────────┤ │
│ │ (VK) Vikash Options 09:58:11 >│ │
│ │      Book profit near 140     │ │
│ │      1 trade today            │ │
│ ├──────────────────────────────┤ │
│ │ (G3) Group 3           —     >│ │ ← no title known, no messages
│ │      No messages yet          │ │
│ └──────────────────────────────┘ │
├──────────────────────────────────┤
│  Chart   Signals  Telegram Health│
└──────────────────────────────────┘
```

Desktop: status cards and verdict counts on top, then two columns. Groups are on the left (340 px, stays in place while scrolling) and the open group is on the right. With no group picked, the right side says "Pick a group to see its trades."

- Groups are sorted by newest activity.
- The round icon has a colour fixed per group, with the title's initials.
- Title: the channel name from Telegram. A basic group, or a channel the poller did not find, shows `Group N`.
- "N trades today" counts calls sent today (IST). "● N open" counts trades waiting for entry or holding.

## 3. Screen 2: one group

```
┌──────────────────────────────────────┐
│ ←  (TC) TCI Calls                    │ ← back (phone only); stays on top while scrolling
│         2 trades · 1 open            │
│ [All] [Open] [Closed]   (○) Other messages (14)
│ ┌──────────────────────────────────┐ │
│ │[Waiting for entry] #2690 11:02:10▾│ │ ← newest trade, opened if open
│ │BUY NIFTY 25900CE above 98 SL 90 …│ │
│ │1 context · last: FIRST_TICK 11:0…│ │
│ │ … (expanded, see section 4) …     │ │
│ └──────────────────────────────────┘ │
│ ┌──────────────────────────────────┐ │
│ │[Dropped]           #2672 10:23:22▾│ │
│ │BUY NIFTY 25800PE above 105 SL 10…│ │
│ │edited ×1 · 2 context · last: DRO…│ │
│ └──────────────────────────────────┘ │
└──────────────────────────────────────┘
```

- Trades are newest first. An open trade has an accent border.
- Collapsed card: trade status, message number, sent time, parsed call, edit count, context count, last event and its time.
- Filters: All, Open (waiting for entry, in trade, partly sold), Closed (all other).
- "Other messages" shows the group's other messages as the chat thread.

## 4. Expanded trade

```
┌────────────────────────────────────────────┐
│[Dropped] #2672 10:23:22                   ▴│
│BUY NIFTY 25800PE above 105.00 SL 103.00 …  │
├────────────────────────────────────────────┤
│CALL AND EDITS                              │
│ ┌────────────────────────────────────────┐ │
│ │#2672        [🤖 LLM agreed] [Call taken]│ │
│ │F&O | ⚡ INTRADAY                         │ │
│ │🟢 BUY NIFTY PE 25800 …                  │ │
│ │Buy Nifty PE 25800, entry 105-103, …     │ │ ← LLM English
│ │BUY NIFTY 25800PE above 105.00 SL 103.00 │ │
│ │armed on regex, regex + LLM agree: …     │ │
│ │                                10:23:22 │ │
│ └────────────────────────────────────────┘ │
│ ┌────────────────────────────────────────┐ │
│ │#2672        [🤖 LLM agreed] [Call taken]│ │ ← the edit
│ │…                         edited 10:30:07│ │
│ └────────────────────────────────────────┘ │
│CONTEXT (2)                                 │
│ ┌────────────────────────────────────────┐ │
│ │#2673   [🤖 LLM read] [In trade context] │ │
│ │↩ #2672  F&O | ⚡ INTRADAY …             │ │
│ │wait karo 105 ke upar                    │ │
│ │Wait, above 105                          │ │
│ │                                10:24:02 │ │
│ └────────────────────────────────────────┘ │
│EVENTS                                      │
│ (table, see "Events in plain words" below) │
└────────────────────────────────────────────┘
```

- **Call and edits**: each version of the call is a bubble with its text, the LLM's English, the parsed call, and the reason.
- **Context**: each linked message is a bubble with its verdict and LLM status. A reply shows the quoted message.
- **Events**: one time-ordered list for the whole trade. A `CALL` row and an `EDIT` row mark when each version arrived. The ⏱ line is the latency of the first read.

### Events in plain words

Each event is one table row. The technical text (prices in paise, contract codes, internal names) is turned into plain words; hover a row to see the original text.

| Time | Step | What happened | After message |
|---|---|---|---|
| 10:23:24.000 | Call read | Message read as: BUY NIFTY 25800PE above 105.00 SL 103.00 TGT 120.00,132.00 | |
| 10:23:24.004 | Watching | Watching NIFTY 25800 PE (1 Dec). Buy when the price goes above ₹105.00; stop loss ₹103.00. Waits up to 90 min. Read by: fast pattern read, LLM checks after. | +4ms |
| 10:23:24.071 | First price | First live price after the call: ₹106.35. First price age 1.09 s. | +71ms |
| 10:23:46.833 | Cancelled | Not bought: the price fell to ₹102.85, below the stop loss ₹103.00, before it reached the entry ₹105.00. | +23s |
| 10:30:07.000 | Call edited | Caller edited the call: BUY NIFTY 25800PE above 105.00 … | |
| 10:30:07.006 | Watching | Watching NIFTY 25800 PE (1 Dec). Buy when the price goes above ₹105.00; … | +6ms |
| 10:30:07.096 | First price | First live price after the call: ₹94.45. First price age 833 ms. | +96ms |
| 12:00:08.328 | Cancelled | Not bought: the price did not reach the entry ₹105.00 within 1 h 30 min. | +90m 00s |

"First price age" is the time from the exchange's stamp on the first price after the call to our server. We subscribe to the contract when the call arms, so that first price is often a snapshot of the contract's last update; the age can be larger than the live feed delay. The server clock is not NTP-corrected for it. The row tooltip says the same.

Below the table, one "Speed" line keeps the latency summary (Telegram to us, read time, then each step).

On a phone each row takes two lines: time, step and "after message" on the first, the text under them.

Other steps in plain words:

| Step | Example text |
|---|---|
| Buy signal | Buy 3 lots of NIFTY 25800 PE (1 Dec) at ₹105.20. Stop loss ₹103.00, targets ₹120.00, ₹132.00. |
| Order filled | Paper order filled: 225 qty of NIFTY 25800 PE (1 Dec) at ₹105.30 (signal price ₹105.20). |
| Target 1 hit | First target ₹120.00 reached (price ₹120.10, bought at ₹105.20). Selling 2 of 3 lots; the rest aims for ₹132.00. |
| Part sold | Sold 2 lots (150 qty) at ₹120.10. 1 lot kept for the target ₹132.00. |
| Stop raised | Stop loss moved from ₹103.00 to ₹105.20 (T1 hit). |
| Sold | Stop loss hit: the price fell to ₹102.90, at or below the stop ₹103.00 (bought at ₹105.20). |
| Sold | Sold at target: the price ₹132.10 reached the target ₹132.00 (bought at ₹105.20). |
| Caller: Active | The caller said the call is active. Buying is allowed now. |
| Levels set | Set by hand on the dashboard: stop loss ₹100.00, target ₹130.00. |

Refused, Entry refused, Edit ignored and notes keep their original text. Any detail the rules do not know is shown as sent. The rules are in `frontend/src/components/telegram/humanize.ts`; if the backend wording changes, that row falls back to the original text.

## 5. Status rules

### Trade status (from the events, in order)

| Events | Status | Open |
|---|---|---|
| ARMED (wait-for-Active channel), FIRST_TICK, AT_STOP_WAITING | Waiting for caller | yes |
| ACTIVE (caller confirmed) | Confirmed, buying | yes |
| ARMED, REPLACED, FIRST_TICK (buy-on-price channel) | Waiting for entry | yes |
| ENTERED, PARTIAL_FILLED, FILLED | In trade | yes |
| PARTIAL_EXIT (T1, part of the lots sold) | Partly sold | yes |
| EXIT, reason "TG TARGET …" | Closed at target | no |
| EXIT, reason "TG SL / RAISED STOP / MANUAL STOP …" | Stopped out | no |
| EXIT, other reason (dashboard, kill switch) | Closed | no |
| DROPPED | Dropped | no |
| REFUSED, ENTRY_REFUSED | Refused | no |
| none, call taken today | Sent, no event yet | yes |
| none, readers disagree / LLM too slow / refused | Not taken: … | no |

A new ARMED after a drop or a refusal (an edit re-arms) sets the status back to "Waiting for entry". It never changes a held position. A FIRST_TICK after entry is ignored.

### LLM status (per message)

| Message | LLM chip |
|---|---|
| verdict Readers disagree | Readers disagree (red) |
| verdict LLM too slow | LLM too slow (amber) |
| verdict Fast exit, LLM disagrees | LLM disagrees (amber) |
| verdict Error | Read error (red) |
| reason has "LLM agree" | LLM agreed (green) |
| reason has "LLM audits" / "held until the LLM" | LLM checking (blue) |
| has an English reading | LLM read (blue) |
| Noise, Skipped, Too old | Not sent to LLM (grey) |
| other | Regex only (grey) |

### Event dot colours

Green: ENTERED, FILLED, TARGET. Red: REFUSED, DROPPED, STOP, ERROR, REJECT. Amber: EXIT, PARTIAL_EXIT. Blue: ARMED, REPLACED, FIRST_TICK, SL_*. Grey: CALL, EDIT, notes and all others.

## 5b. Calls that wait for the caller's "Active"

Channels in `STRAT_TG_WAIT_ACTIVE` buy only when the caller confirms. Before that, the price only waits:

| What happens before Active | Result |
|---|---|
| Price rises above the entry | Keep waiting. No buy without Active. |
| Price falls to the stop loss | Keep waiting (changed: it used to cancel). One "Price at stop" row is shown. |
| Caller says Active, price between stop and cap | Buy order up to entry + cap, in option premium points: NIFTY 5, SENSEX 10, BANKNIFTY 10 (`STRAT_TG_ENTRY_CAP_POINTS`). |
| Caller says Active, price below entry (above stop) | Bought. Stop moves down by the same gap, so risk from our price stays the call's (event `EARLY_FILL`). Caller's targets stay. |
| Caller says Active, price already above entry + cap | Not bought: "premium above cap when Active". No order is sent. |
| Caller says Active, price at or below the stop (after being above it) | Not bought: "at stop when Active". |
| No Active within the wait window (90 min) | Dropped: "the caller did not confirm (Active) within 1 h 30 min". |

Example, call #2672 with the new rules:

| Time | Step | What happened |
|---|---|---|
| 10:23:24.004 | Watching | Waiting for the caller to confirm (Active) on NIFTY 25800 PE (1 Dec): entry ₹105.00, stop loss ₹103.00. Waits up to 90 min, then drops. |
| 10:23:24.071 | First price | First live price after the call: ₹106.35. First price age 1.09 s. |
| 10:23:46.833 | Price at stop | Price ₹102.85 touched the stop loss ₹103.00. Still waiting for the caller; not cancelled. |
| 11:53:24 | Cancelled | Dropped: the caller did not confirm (Active) within 1 h 30 min. Entry was ₹105.00. |

### Live price

Each trade card shows the live price of the picked option under the call line: `Live ₹106.35 · entry ₹105.00 · stop ₹103.00`. Green at or above entry, red at or below stop. It comes from the same ticks as the rest of the dashboard (`pub:tick:*`), so it moves only while stratengine is subscribed to that contract (from arming until the trade ends). Without a tick it shows "—, no tick yet".

## 6. How messages are linked to a trade

1. `call_msg_id`: new field. tgsignal sets it on every follow-up and context message it links to a call.
2. Fallback for messages read before this deploy: "call N:" at the start of the parsed summary (follow-ups).
3. Fallback: the message replies to a call of the same group.

A context message from before this deploy that is not a reply is not linked; it shows under "Other messages".

## 7. Backend changes

- `model.TGMessageView.CallMsgID` (`call_msg_id`), set from the reader's decision in `handler.show`.
- `model.TGTelegramStatus.ChatTitles` (`chat_titles`), filled from the poller's dialog scan (`findChannels`). Only channels get a title; basic groups and runs with the poller off (`TG_POLL_INTERVAL=0`) show `Group N`.
- From the earlier step on this branch: each trade event is stored with its exact time and detail (`TGStage.ts`, `detail`), handler notes are stored as `NOTE`, and a mutex guards the stage list.

## 8. Files

Backend:
- `backend/internal/model/tgstatus.go`
- `backend/internal/tgsignal/handler.go`, `service.go`, `poll.go`, `status.go`
- tests: `handler_test.go` (`TestStatusChatTitles`), `tradectx_test.go` (call links)

Frontend (`frontend/src/components/telegram/`):
- `TelegramPanel.tsx`: loads data, status, layout, routing
- `GroupList.tsx`: screen 1
- `GroupScreen.tsx`: screen 2 and the trade card
- `chat.tsx`: message bubble, chat thread, event list
- `groups.ts` + `groups.test.ts`: groups, trades, linking, trade status, LLM status, event timeline
- `shared.tsx`: verdict labels and small helpers
- `timeline.ts` + `timeline.test.ts`: event parsing and times
- `humanize.ts` + `humanize.test.ts`: plain-words text of events
- `frontend/src/App.tsx`: route `/telegram/:chatId`
- `frontend/src/services/api.ts`: new fields

Checks: Go `tgsignal`, `model`, `gateway` pass; frontend `tsc -b`, 249 tests, and `npm run build` pass.

## 9. Open points for review

1. **Only the last 100 messages** are kept (`tgMessagesKept`). Older trades and their context drop off the group screen.
2. **Titles** exist for channels only. Basic groups show `Group N`.
3. **"Closed at target" / "Stopped out"** read the EXIT reason text from `strategy/telegram_signal.go`. If that wording changes, the trade shows as plain "Closed".
4. **Status from old rows**: rows saved before this branch have events only as text with whole-second times. Their order among CALL/EDIT rows can be off by up to one second.
5. **Not seen in a browser yet.** The drawings come from the code.

## 10. How to view

```bash
./scripts/air_local.sh            # local stack + frontend
# or, against production data (read-only):
cd frontend && npm run dev
```

Open `/telegram`. For the phone layout, open devtools (F12), turn on device mode, and pick a 390×844 phone in portrait. Production data has no `call_msg_id` or titles until the backend change is deployed, so the fallbacks in section 6 apply.
