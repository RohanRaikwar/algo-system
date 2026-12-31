# Real orders: gaps found in the buy and sell path, and the fixes

Status: gaps 2 and 3 fixed (2026-12-31, `orderexec/exit_retry.go`, tested with the fake broker only). Gaps 1, 4, 5 and 6 are open. Gap 1 is avoided by a rule: sell only through our system, never in the Angel app. Audit date: 2026-12-31, branch `feat/tg-active-price`.

Source for the Angel notice in gap 2: https://www.angelone.in/news/market-updates/what-s-changing-in-angel-one-s-smartapi-access-from-april-1-2026 (forum reply: https://smartapi.angelone.in/smartapi/forum/post/18960)

## Context

The user asked to check the real-order code for gaps in buying and selling. I read the whole path in `backend/internal/orderexec` and its callers in `backend/internal/stratengine`.

**How sure each gap is:** gap 1 is proven by four failing tests. Gaps 2 to 6 come from reading the code; each gets a failing test before it is fixed. If a test does not fail, that gap is dropped and reported. Nothing was tried with the real broker.

## What already works (by reading the code)

- A repeated signal does not buy twice. Every buy is saved before it is sent.
- If the reply to an order is lost, the order is looked up at Angel, not blindly sent again.
- Our stop and our exit are normally the same order, so they cannot both sell.
- A buy that fills only partly is kept and sold with the right quantity.
- The kill switch, day loss limit and margin check stop buys only, never sells.
- A restart picks up open trades and unfinished sells.

## Gaps, most dangerous first

| # | Gap | What can happen |
|---|---|---|
| 1 | You sell in the Angel app, then our system sells too, before the 60-second check has seen it twice (up to about 2 minutes) | Double sell: an open short position. Our stop order also stays at Angel and can sell |
| 2 | A sell not filled after 3 price changes becomes a MARKET order. If Angel refuses that change, the old price stays and nobody changes it again | The sell hangs while the price falls |
| 3 | A failed sell is retried 4 times in about 2 minutes, then only at 15:29:30. Three failure cases are never retried: no broker session, the sell never reached Angel, and "position flat" when Angel still holds it or cannot be read | The trade stays open after the exit. The strategy has already forgotten it |
| 4 | Buy price ₹10 or less: no stop order is placed at Angel, even when the call gives a valid stop | If our system or the price feed stops, the trade has no protection |
| 5 | Angel accepts a buy and then rejects it, or the buy cannot be saved: the strategy is not told | The dashboard shows a trade that does not exist, and the channel stays blocked |
| 6 | Angel refuses to move our stop or to switch it to the target: only a log line | The stop stays at the old, lower price without anyone knowing |

**About gap 2:** Angel's notice (updated 13 Mar 2026) says market orders are "strictly prohibited for algorithmic trading". A forum reply marked "admin" says they are converted to limit orders. I could not confirm which is true today, so the fix avoids MARKET whenever a price is known.

## Fixes

1. **Sold in the Angel app** (new `orderexec/outside_sale.go`). This is not the 2-second check you stopped: nothing polls.
   - **At once:** when Angel's order feed reports a completed SELL that is not ours on a contract we hold, check that position immediately. Hook: `HandleOrderUpdate` in `push.go`. Whether the feed also reports app orders is not confirmed, so the next step does not depend on it.
   - **Before our first sell:** read Angel's positions, waiting at most 400 ms (`brokerNetQty`, `heldByOthers`). This runs before `exitByStopModify`.
     - Angel holds the full quantity, or does not answer in time: sell as today.
     - Angel holds less: confirm in the order book that a SELL without our tag was filled after our buy. Only then book that sale, cancel our stop, and sell just what is left. Without that proof, sell as today; Angel's position list can be late after a fresh buy.
   - **Before a cancelled stop is placed again:** same check, in `sweepOne`.
   - **Cost:** every real sell can start up to 400 ms later.
2. **Sell that hangs** (`chase.go` `awaitFill`, and `settleExit`): the last step becomes a LIMIT 5 % below the bid. While the sell is still open, set a new price every 2 seconds until it is filled or ended. MARKET is used only when no price is known.
3. **Retries** (`position_state.go`): after the 4 quick retries, continue every 60 seconds while the market is open, with one alert. The three missing cases, and `sendDeferredExit` without a session, also use `scheduleExitRetry`. Each retry already checks what Angel holds before it sells.
4. **Stop on cheap options** (`placeStop`): decide from the actual stop price (`stopLevels`), not from the ₹10 default. If the call gives no usable stop, use half of the buy price.
5. **Tell the strategy** (`executeReal`, `onBuySettled`, `settleUnknown`, `ResumeSettlement`, `settleStalePending`): call `notifyEntryDropped` wherever a buy ended with nothing bought, and alert.
6. **Refused stop move** (`levels.go`): alert once per position, and try again in the 60-second `SweepProtection`.
7. Update the order section in `CLAUDE.md`.

The rules for when an order is real do not change.

**As built (fixes 2 and 3):** a stuck sell is priced 5 % under the bid and re-priced every 2 seconds, also after a restart. A failed sell is sent again every 2 seconds for 2 minutes, then every 15 seconds until the market closes. "Flat" is believed only after two readings. Before any repeated sell, the order book is checked for an earlier sell that arrived late, so our own system does not sell twice (`double_sell_test.go`).

## For you to do (settings, no code)

- **Alerts:** `STRAT_NOTIFY_WEBHOOK` is empty in `.env` and `.env.prod`. Unless the server sets it elsewhere, "close manually" alerts go only to the log and nobody sees them. Set it before trading real money.
- **Total day loss:** `STRAT_LIVE_MAX_DAY_LOSS_TOTAL_PAISE` is off by default. Each channel has its own ₹2,000 limit, so several channels can lose more together.
- **Own trades in the same Angel account:** an option position our system does not know stops all new buys until it is closed. This is on purpose.

## Verification

- Failing tests first, with the fake broker only; no real orders.
- Gap 1: the four failing `TestPhone_*` tests must pass and the other four stay green. New tests: positions late after a fresh buy (must still sell), positions slow or unreadable (must still sell), two channels holding the same contract, and a sale reported by the order feed.
- Gaps 2 to 6: at least one test each, including a refused MARKET change, a price that keeps falling, a fifth retry, a ₹8 option with a ₹4 stop, and a buy rejected after it was accepted.
- `go vet`, all Go tests, and race tests for `orderexec` and `stratengine` (never two `stratengine` runs at once).
- Still unproven afterwards: how the real Angel account behaves. The first real trade should be one lot, watched by you.

## Not in this plan

- The four finished features on this branch stay uncommitted until you say so.
