# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Commands

All Go commands run from `backend/`. The Go module is `trading-systemv1`, so imports are `trading-systemv1/internal/...` even though the code lives under `backend/`.

```bash
# Backend
cd backend
go build ./...
go test ./...
go test ./internal/orderexec/ -run TestName -v      # single test
go test -race ./...
go vet ./...

# Frontend
cd frontend
npm run dev        # vite dev server
npm test           # vitest run
npm run build      # tsc -b && vite build
```

### Running the stack

Both scripts run five services under `air` live-reload and source their own env file. Run from the repo root:

```bash
./scripts/air_staging.sh      # .env.staging, STAGING_MODE=true  — simulated feed
./scripts/air_production.sh   # .env.prod,    STAGING_MODE=false — Angel One live feed
./scripts/air_local.sh        # .env only,    STAGING_MODE=false — live feed, paper orders, + frontend
```

Frontend is started separately (`cd frontend && npm run dev`, http://localhost:5173), except by `air_local.sh`, which starts it too (`NO_FE=1` skips it). `frontend/.env` sets `VITE_API_URL` to the Railway deploy, so a plain `npm run dev` talks to production; `air_local.sh` runs vite with `VITE_API_URL=` (empty) so the vite proxy sends `/api` and `/ws` to the local gateway.

`air_local.sh` is the local dev run: production build and services, env from the repo-root `.env` alone (`backend/run_local.sh`). `air_production.sh` loads `.env` and then `.env.prod`, and `.env.prod` sets `STRAT_LIVE_ORDERS=true`; `.env` keeps it `false`. tgsignal starts only when `.env` sets `TG_API_ID`.

Individual services: `cd backend && go run ./cmd/<name>/`. `backend/cmd/` holds only deployed binaries: the five services below plus `exitwatch`, `archiver`, `backfill` (container start) and `tickserver` (staging feed). One-off diagnostic tools live in `backend/cmd/tools/` (`go run ./cmd/tools/listorders`, `testbalance`, `checkscrip`, `teststrike`, …). `go run ./cmd/tools/tgmisses [-days 7] [-chat ID]` lists the Telegram messages only the LLM could read (calls, follow-ups, targets) from the tgsignal journal, grouped by message shape with each channel's regex read rate: the top shapes are the next regex rules. The dashboard's Telegram card shows today's regex read rate per channel (`TGStatus.Reads`).

## Architecture

### Five processes, Redis is the only bus

The system is **not** one binary. Five separate processes communicate exclusively through Redis pub/sub and keys. No process holds a pointer into another's memory, so any new cross-service data path is a Redis channel, not a Go interface.

```
Angel One WS ──▶ mdengine ──▶ ticks + 1s candles ──▶ Redis
                                                       │
                          indengine ◀──────────────────┤   (indicator computation)
                          stratengine ◀────────────────┤   (signals, orders, P&L)
                          analyst ◀────────────────────┤   (market state, S/R)
                          api_gateway ◀────────────────┘   (REST + WS to browser)
                                  │
                                  ▼
                            frontend (vite/React)
```

| Service | Role |
|---|---|
| `mdengine` | Angel One WebSocket ingest, tick normalization, 1s OHLC aggregation, fan-out to Redis + SQLite |
| `indengine` | Indicator computation (:9095) |
| `stratengine` | Strategy evaluation, order execution, portfolio and P&L tracking |
| `analyst` | Market-state and support/resistance detection |
| `api_gateway` | REST + WebSocket to the browser (`GATEWAY_ADDR`, default `:9090`) |

`api_gateway` never calls into `stratengine`. State reaches the dashboard by `stratengine` writing a Redis key (for REST) and publishing the same payload (for WS push); the gateway subscribes and fans out. Follow `publishPnLSummary` in `internal/stratengine/lifecycle.go` when adding new dashboard state.

### Redis channels

Channels the gateway forwards to the browser are listed in `dynamicPubSubPatterns` (`internal/gateway/pubsub.go`). Note which are wildcard patterns — those carry a dynamic suffix (token, timeframe):

| Pattern | Published by |
|---|---|
| `pub:tick:*` | store/redis |
| `pub:ind:*` | stratengine |
| `pub:analyst:*` | analyst |
| `pub:signal` | stratengine |
| `pub:orders` | stratengine |
| `pub:pnl` | stratengine |
| `pub:strike` | stratengine |
| `pub:sr` | stratengine |
| `pub:srx` | stratengine (SR views of extra underlyings, map by index key) |
| `pub:refused` | stratengine |
| `pub:strikesel` | stratengine |
| `pub:strikeselx` | stratengine (strike selection of extra underlyings, map by index key) |

Every channel and snapshot-key name is a constant in `internal/model/channels.go`; `model.TestChannelNamesOnlyInChannelsGo` fails on a `"pub:"`/`"cmd:"`/`"config:"` literal anywhere else under `internal/`. Shared payloads live in `model` too (`ExitRequest`, `PositionContextSet`, `RefusedEntry`/`RefusedView`).

Telegram calls and follow-ups go tgsignal → stratengine through Redis Streams `stream:tgsignal` / `stream:tgfollowup` (field `p`, ~2000 entries; also still published on `cmd:tgsignal` / `cmd:tgfollowup` for one release): stratengine reads each from the last id it applied (`stream:*:last`, `readTGStream`), so a restart or a dropped connection loses no call or exit. Calls older than 2 min are refused as before; an exit (exit, SL hit, all targets) is applied at any age within its IST day, other follow-ups only within 2 min.

`pub:candle` is not in that list: the hub subscribes the candle channels of its configured tokens explicitly (`buildChannels`). `pub:market:state`, `pub:poscontext` and all `cmd:*`/`config:*` channels are internal-only. A new channel must be added to `dynamicPubSubPatterns` before the hub will fan it out, and classified in `gateway/channels_contract_test.go` (browser or internal); the frontend then consumes it via `envelope.channel` switching in `frontend/src/hooks/useWebSocket.ts`.

### Gateway delivery guarantees

`internal/gateway` implements per-channel monotonic sequence numbers (`channel_seq`) for gap detection, per-channel replay ring buffers (`replay_buffer.go`) for backfill, and `SNAPSHOT` for full resync. Clients reconnect frequently, so any new channel should carry a sequence number and fit this replay contract rather than assuming a stable connection.

## Conventions that bite

**Money is `int64` paise, never `float64`.** `1 INR = 100 paise`. This holds across `model.Tick`, candles, P&L, and order prices. Introducing a float intermediate anywhere in this chain is a bug.

**Timestamps have named provenance.** `model.Tick` carries both `EventTS` (exchange-provided canonical time) and `TickTS` (local arrival). Use `Tick.CanonicalTS()`, which prefers `EventTS`. Do not collapse the two.

**Storage is accessed through ports.** `internal/model/ports.go` defines `CandleWriter`, `CandleReader`, etc. Redis and SQLite implementations satisfy them. Business logic depends on the interface, not the concrete store.

**Consumer-defined interfaces.** Packages define narrow interfaces where they consume, rather than importing the producer's concrete type (see `orderexec.PnLTracker` and `SetPnLTracker`). Preserve this when wiring new components — it is what keeps `orderexec` from importing `portfolio`.

## Order safety

Real orders require **all three** conditions in `internal/orderexec/executor.go`:

```go
isRealOrderStrategy := oe.IsRealStrategy(sig.StrategyName)   // STRAT_LIVE_STRATEGIES allowlist
sendReal := isRealOrderStrategy && live                      // live = oe.live && oe.sessionOK && oe.api != nil
```

The allowlist defaults to `NIFTY50_FNO` (which no registered strategy uses), so nothing goes live unless `STRAT_LIVE_STRATEGIES` names a running strategy. Everything else falls through to paper mode with a synthetic `PAPER_*` order ID. `oe.live` comes from `LiveOrders` config and is force-downgraded to `false` if Angel credentials are missing or the session fails to establish. Any change touching this gate changes whether real money moves — treat it accordingly. Automated closers (exitwatch, exit policy) never act on a real strategy (`Service.isRealStrategy`).

Real entries additionally pass, in `ExecuteSignal`: rate limiter, circuit breaker (`cb.Allow()`, so an open breaker recovers; broker business rejections such as margin do not count as failures, see `isBrokerFault`), daily max loss (`STRAT_LIVE_MAX_DAY_LOSS_PAISE`), and lot sizing (qty = `STRAT_LIVE_LOTS` × instrument-master lot size, refused if unknown or above `STRAT_FREEZE_QTY`). `STRAT_QTY` sizes paper trades only. Protection (`STRAT_PROTECTION`, `internal/orderexec/protection.go`): default `sl` places one resting SELL `STOPLOSS_LIMIT` order (`STRAT_GTT_SL_PAISE` below entry, or, for a BUY carrying `Signal.StopPaise` — Telegram trades — at that stop, limit ₹0.50 below) after a fill. Telegram levels (`internal/orderexec/levels.go`): `MoveStop` modifies the resting stop up whenever the strategy's stop rises (ladder, follow-up, late fill, dashboard; stratengine `syncTGLevels`, also after a restore), never down; with `Signal.TargetPaise` the same order switches to a LIMIT SELL at the target when the LTP comes within ₹2 of it (`TargetMode`, from `UpdateLTP`) and back to the stop ₹3 below (at most one switch per 2 s); Angel has no OCO, so stop and target never rest together. A real target exit (`ExitKind` "target") never sells at market: the order rests as a LIMIT SELL at the target (`exitAtTarget`) and the watch turns it back into the stop if the price falls ₹3 below; stop, caller, EOD and kill-switch exits still sell at market at once (and override a resting target). The order target is T1 with `STRAT_TG_EXIT_ALL_AT_T1` (default), else the last caller target when T1 sells only part (real positions are not split). A real exit first modifies the resting stop into a marketable LIMIT (`exitByStopModify`, `STRAT_EXIT_MODIFY_STOP`, default on): one call, the stop and the exit are the same order, so nothing can sell twice. If the broker refuses that modify, the exit cancels the stop and confirms it in the order book **before** selling; a stop that already filled closes the position with no SELL, and an unconfirmed cancel holds the exit back (retried) rather than risk selling twice. Failed/partial exits re-arm the stop. `SweepProtection` (called from the reconcile loop in market hours) books filled stops and re-places missing or expired ones (stops are DAY orders). `gtt` keeps the older GTT rules; their target is off by default (`STRAT_GTT_TARGET_BPS=0`) because GTT rules are not OCO.

Execution (`STRAT_EXEC_MODE`, `internal/orderexec/chase.go`): default `chase` sends a marketable LIMIT (quote/LTP ± `STRAT_CHASE_TICKS`), re-priced up to `STRAT_CHASE_REPRICES` times. An unfilled BUY is cancelled (partial fill kept) and never chased more than `STRAT_CHASE_MAX_BPS` above its first price; a SELL ends as MARKET. A BUY with no price is refused. `market` uses `STRAT_FNO_ORDER_TYPE` as before. A signal with `EntryLimitPaise` (Telegram calls: trigger + cap in option premium points per underlying, `STRAT_TG_ENTRY_CAP_POINTS`, default NIFTY=5,SENSEX=10,BANKNIFTY=10; other underlyings `STRAT_TG_ENTRY_CAP_PAISE`, default 1000) is a resting entry instead (`internal/orderexec/resting.go`): a `STOPLOSS_LIMIT` BUY the exchange fires at `EntryTriggerPaise` while the LTP is below it, else a LIMIT at the cap; never re-priced. Every Telegram channel waits for the caller's confirmation ("Active" or a price post) with `STRAT_TG_CONFIRM_ALL` (default on; off = per-channel `STRAT_TG_WAIT_ACTIVE` / dashboard toggle). On that confirmation a premium already above entry + cap drops the call, no order ("above cap when Active"). Wait-for-Active channels send no trigger: the caller's activation message alone sends a LIMIT at the cap in the same step, without waiting for a premium tick or checking our price against the call's stop. Before Active the price never drops a waiting call: a touch of its stop is only reported (`AT_STOP_WAITING`, once); Active while our last price is at or below the stop buys anyway (cap path): the stop, and default targets, move down to the call's distance from the buy price (`rebaseLevels`, event `REBASED`; `FillEntry` refits them to the fill); the no-cap path (`STRAT_TG_ENTRY_CAP_PAISE=0`) still refuses it. No Active within the arm window expires it ("no Active from the caller"). The entry stays `Pending` and the order worker returns at once; push/poll settle it. An exit, or `EntryExpiresAt` (the call's arm window), cancels it (variety-aware); a partial fill is kept and sold. An unfilled end calls the entry-drop listener so the strategy forgets the trade (`ENTRY_REFUSED`). Paper resting entries fill at the trigger; above the cap they wait like the real LIMIT (`restPaper`/`waitPaperResting`, `resting.go`): Pending, filled at the first paper price at or below the limit, dropped at `EntryExpiresAt`, withdrawn by an exit (no SELL), resumed after a restart; without a window they are refused. Paper exits at a level (`Signal.ExitAtPaise`/`ExitKind`) fill like the resting order: a target at the target, a stop at the stop unless the price gapped below its ₹0.50 band (`paperLevelFill`). Ticks carry the Quote feed's day high (`Tick.DayHigh`); a rise of it between two ticks of a held Telegram trade counts as a touch, so a target hit between Angel's snapshots still exits there. A fill above the call's entry (late) moves the strategy's stop up by the difference, once (`TelegramSignal.shiftForLateFill`, event `LATE_FILL`; a hand-set stop is kept); the targets stay exactly as the message, the LLM or the defaults set them. A fill below the call's entry (early) moves the stop down by the difference, once, so the risk from our price stays the call's (`shiftForEarlyFill`, event `EARLY_FILL`); the caller's targets stay, default targets move with the stop. The exchange stop follows through `OrderExecutor.LowerStopAfterFill` (stratengine `tgFilled`), the only way a stop ever moves down: once per position, never with an exit out, in target mode or at/above the LTP; a broker refusal keeps the higher stop. Telegram calls without a stop or targets get defaults in `tgsignal`, in option premium points from the call's entry, per underlying (`TG_DEFAULT_SL_POINTS`, default NIFTY=10,SENSEX=30,BANKNIFTY=30; `TG_DEFAULT_TARGET_POINTS`, default NIFTY=10,SENSEX=25,BANKNIFTY=25, several targets as `BANKNIFTY=20/30`, the older `20,30` form applies to every underlying). A trade on default targets buys `STRAT_TG_DEFAULT_TARGET_LOTS` (1, paper) and exits it all there. A call armed on the regex with default targets does not exit at a target for `STRAT_TG_TARGET_HOLD` (3s) after publish, so the LLM's `set_targets` can come first (events `TARGET_HOLD`/`TARGET_HOLD_END`; the exchange order gets no target until then); stops are never held. tgsignal polls followed channels besides Telegram's push, one channel per tick within a request budget (`TG_POLL_RPS`, default 8/s, `poll.go` `pollBudget`), so polls never burst: a channel with an open call (armed, waiting for Active, or held; `contexts.hasOpen`) every `TG_POLL_INTERVAL` (default 1s in market hours) and first, the others every `TG_POLL_COLD` (default 2s), stretched when the budget cannot carry them. A FLOOD_WAIT pauses all polling for its time and halves the budget (floor 1/s), which climbs back 0.5/s per clean 10 min; the dashboard's Telegram card shows the rate, both intervals and the last FLOOD_WAIT. mdengine and tgsignal measure the host clock's NTP offset at start and every 10 min (`internal/clockcheck`, best of 4 queries by round trip, logged hourly or when it moves 20 ms; `CLOCK_CHECK_NTP`, default time.google.com, `off` disables). tgsignal takes it out of the Telegram send → receive time (`model.TGRecvLagMS`, `recv_lag_ms` on calls, follow-ups and dashboard rows); Telegram's send time is whole seconds, so the dashboard and the `⏱` logs show that lag as a 1 s range (`TGRecvLagRange`) and `tg_sent_to_recv` records its middle. `feed lag` is not corrected. With `STRAT_TG_CALL_TARGETS` (default on) a TG trade buys `STRAT_TG_LOTS` (3) lots and, with `STRAT_TG_EXIT_ALL_AT_T1` (default on), sells all of them at T1, paper and real (the exchange order's target is T1; later targets only drive the stop ladder). A target sells `STRAT_TG_TARGET_EARLY_PAISE` (default ₹2) below its price, so a touch fills: the exit triggers there, the real LIMIT SELL and the paper fill are there (`sellAt`; never at or below our entry, then the target itself). With it off, it sells `STRAT_TG_T1_EXIT_LOTS` (2) at T1 with an EXIT carrying `Signal.ExitLots` (journaled as `PARTIAL_EXIT`), and the rest at the last target or the stop ladder (a real position rides whole to the last target). When the regex and the LLM agree on a call but the regex found none of its targets (defaults) or fewer, tgsignal sends the LLM's targets as a `set_targets` follow-up (`betterTargets`, `router.verified`; targets above entry + `TG_LLM_TARGET_MAX_R` (6) × risk are dropped as misreads). A default stop is not compared (`callDiff`): the LLM's stop read from the message is sent as `move_sl` when it is above the default; the strategy applies them to the waiting call or the open trade (`setTargets`, event `TARGETS_SET`). Target words: TARGET, TGT, TG. A caller's reply that gives the call's targets ("TGT 140/160", `reLocalTargets`, else the LLM's `set_targets` follow-up action) sends `set_targets` at once for a waiting call or an open trade; only ascending targets above the call's entry count, and a target marked reached ("Target 140 ✅") is not one. A caller's note that one numbered target is done ("FIRST TG DONE ✅", "T1 done"; `reTargetStep` in `tgsignal/router.go`) is context only and never closes the trade; only "all targets done" or an exit does. A caller's edit that re-arms a dropped call (stratengine `ARMED`/`REPLACED`) re-opens its trade context in tgsignal (`tradeCtx.apply`), so later replies (price posts, Active) are read again. LLM scheduler (`internal/tgsignal/llmsched.go`): a bad reply (`json_validate_failed`, cut off, not JSON; `isBadReply`) moves the read to a provider that has not tried it; only 429/5xx/network/timeout count against a provider's circuit breaker. A provider with more than 30 % bad replies over its last 20 reads is skipped for 2 min while another is up. Attempt timeouts are per priority (exit/confirm 4 s, verify 6 s, new 8 s, audit/noise 20 s). An exit, confirm or verify read still unanswered after `TG_LLM_HEDGE_AFTER` (800ms, 0 = off) is also sent to a second provider with budget; the first valid reply wins and the other is cancelled. Per-provider health is on the dashboard's LLM card (`TGLLMStatus.Health`). Word replies to a closed call ("Active nhi hua") still get a lowest-priority LLM read for the dashboard; it is shown and never applied. `Lots`/`ExitLots` are paper only: a real BUY ignores `Lots`, and a partial EXIT of a real position is logged and not sent.

Strike picker and instrument master live in `internal/instruments`; orderexec never imports it (or `internal/strategy`, test-enforced in `deps_test.go`). The executor sees the picker as `ContractSource` and gets lot sizes through `Config.LotSizeOf`; without it every real entry is refused.

Margin (`internal/orderexec/margin.go`): a real BUY is refused when the cached RMS margin (`RefreshMargin`, refreshed by the reconcile loop) is below price × qty × (100+`STRAT_MARGIN_BUFFER_PCT`)/100. An unknown or stale (>3 min) cache lets the BUY through — the broker still checks. No network call on the order path.

Reconcile (`ReconcileAndFix`, every 60s in market hours): when the broker holds **less** of a tracked position on two consecutive passes, the executor books the outside sale at LTP and closes/reduces the position (resizing the stop). Anything else — broker holds more, an unknown position, a short, a `status=false` read — is unsafe: alert and halt new entries (`reconcileHalt`, same effect as the kill switch) until a pass is clean. It never places a trade.

Order-status push (`STRAT_ORDER_WS`, default on; connects only with live orders and a session manager): `smartconnect.OrderStream` follows `wss://tns.angelone.in/smart-order-update` and feeds `OrderExecutor.HandleOrderUpdate` (`internal/orderexec/push.go`). Only terminal pushes (complete/rejected/cancelled) are trusted. They end `confirmFill` / `pollOrderAsync` waits early and book a filled stop at once via `sweepStop`. Non-terminal pushes are ignored and REST polling stays the fallback. Orders are still placed only by REST; Angel One has no order placement over WebSocket.

Order-path changes are proven with fake-broker tests (`fakeAPI` in `fakebroker_test.go`), not paper/shadow runs.

Exits must never be blocked. Existing gates (profit cap, position mutual-exclusion) apply to entries only, so an open real position can always be closed.

Every real order is journaled through `internal/oms` (state machine + ledger + SQLite `STRAT_ORDER_JOURNAL_PATH`, default `data/orders.db`, `synchronous=FULL`). A real BUY claims its intent and is journaled `SUBMITTING` before it is sent, in one SQLite transaction (`Ledger.ClaimAndSubmit`); if either fails, or the intent was already claimed (a replayed signal), the BUY is not sent. With `STRAT_LIVE_ORDERS=true` a missing journal refuses real entries. Exits are journaled best-effort and always sent. Entry keys are deterministic from `Signal.SignalTS` (stamped by `TFEngine` with the candle close or tick time); exit and retry keys stay unique. The Redis snapshot is still the executor's restore source; the journal is the audit trail and the base for the future standalone OMS. Before every real order the executor persists only its own state, to `<STRAT_SNAPSHOT_KEY>:executor` (`persistExecutor`, stamped `ts`); restore uses it when it is newer than the full snapshot's copy. The full snapshot (strategies, P&L, portfolio) is coalesced to at most one write per 250 ms after orders (`requestSnapshot`) plus the periodic loop. `PnLTracker` keeps only the last 200–400 trades (`tradesKept`) so the snapshot stays small. `signalLoop` only admits and dispatches; journal and dashboard publishes run on `reportLoop`. Every real order logs `⏱ … signal→executor | journal | persist | send→ack` and records `orderpath_stage_ms{stage}`; infra notes in `deploy/LATENCY.md`.

Strike selection on the signal path (`signalLoop`, before dispatch) makes no broker call. Entries read the cached option chain (`entryChain`, `STRAT_ENTRY_CHAIN_MAX_AGE`, default 2m), kept warm by `chainWarmLoop`, `strikeSelLoop` and the picker. Contracts come from the instrument master or the day's resolved cache (`LookupOn`/`LookupNearest`, `resolveEntryContract`). A stale chain or unlisted contract refuses the entry and starts one background refresh or lookup, except for SR entries: with no chain (stale or broker error, `errNoGreeks`), NIFTY50_SR and SENSEX_SR buy the strategy's ATM strike without greek checks (NIFTY: nearest expiry at least `SRMinDTE` days out, `resolveATMEntryContract`). `LoadOptionChain` never loads today's expiry, keeps the expiries that loaded when one fails, and on an OptionGreek "Invalid Token" logs the picker's client in again (`greek_session.go`, at most once a minute per client) and retries once. Chain loaders hold `chainLoadMu` across the broker call; `chainMu` only guards the cached value. Still blocking inside `ExecuteSignal` by design: the SQLite journal before a real BUY, the Redis snapshot (3s timeout), and, for a real exit in stop mode, the stop modify (or, when the broker refuses it, the stop cancel + confirm). A resting entry does not wait for its fill.

`internal/orderexec` also holds a sliding-window `RateLimiter` and `internal/circuitbreaker` guards the broker connection. New checks on the order path belong next to these in `ExecuteSignal`, not scattered.

## Multiple underlyings (NIFTY + SENSEX + BANKNIFTY)

`internal/underlying` holds one `Profile` per tradable index: index token, option name and segment (NFO/BFO), strike step, lot and freeze fallbacks, expiry weekday, SR strategy name and an integer point scale. NIFTY is the primary and keeps every pre-existing path byte-identical; listing SENSEX in `INDEX_TOKEN` (`INDEX_TOKEN=NSE:99926000,BSE:99919000`; the first entry is the main index; the older `UNDERLYINGS=NIFTY,SENSEX` also works) adds SENSEX (`BSE:99919000`, options on BFO, strategy `SENSEX_SR`). Option symbols come from the instrument master (`FindOption`), never built by string for non-NIFTY underlyings, because BFO weekly symbols use a different format (`SENSEX26N0564600CE`). The executor routes each order to its contract's segment (`exchangeFor`), reconciles positions keyed by segment+token, and applies per-underlying freeze qty, paper size and opposite-side guard. stratengine runs one SR instance per extra underlying (`underlyings.go`) with scaled point parameters (`STRAT_SR_<KEY>_*` overrides). `go run ./cmd/tools/sensexcheck` verifies the master (and OptionGreek with Angel credentials) read-only. `SENSEX_SR` is paper until named in `STRAT_LIVE_STRATEGIES`. BANKNIFTY (`NSE:99926009`, strategy `BANKNIFTY_SR`, add it to `INDEX_TOKEN`) trades options on **NFO, the same segment as NIFTY**: a segment never identifies an underlying (there is no profile lookup by segment, only `FNOExchTypeOf`); the symbol prefix (`extraProfileOf`) or the strategy name does. Its options are monthly only (`Profile.MonthlyExpiry`, last Tuesday): expiry guesses without the master use `nextMonthlyExpiryDay`. `go run ./cmd/tools/sensexcheck -key BANKNIFTY` checks it. `BANKNIFTY_SR` is paper until named in `STRAT_LIVE_STRATEGIES`. At container start `cmd/backfill` fills missing 1m index candles for every underlying (`BACKFILL_DAYS`, default 30) from Angel and marks those days in `archive_dirty`; the archiver merges marked days into their MEGA day files. It also builds TFs newly added to `ENABLED_TFS` for past days from the stored 1m rows (`backfill.Rebuild`), and rebuilds days whose rows are off the TF's boundaries. TF bar starts come from `model.TFBucket` (frontend `tfBucketSec`): 10m, 30m and 1h start at the 09:15 open, every other TF on clock boundaries. Any new code that buckets TF candles must use it. tgsignal's message journal (`data/tgsignal.db`, table `messages`) is archived the same way, one `tgsignal-YYYY-MM-DD.db.gz` per day, but MEGA keeps only its last `ARCHIVE_TG_MEGA_DAYS` (7) days (older files go to MEGA's rubbish bin, recorded in the manifest's `remote_pruned`, never uploaded again) and the server only the archived day (`ARCHIVE_KEEP_TG_DAYS`, 1: today after the 16:00 run); `tgmisses` and reply-context lookups therefore see only today locally. Candles are archived one file per index per day (`candles-NIFTY-…`, `candles-SENSEX-…`); days from before the split are in a combined `candles-…` file, which the chart reader and restore still read. Candles are built and stored only for the index tokens; option ticks are published (LTP, quotes, premium stops) but no option data is stored (`candleTokenSet`, `internal/mdengine/config.go`).

**Telegram dashboard history**: besides the shared recent list (`tgsignal:messages`, last 100 messages of every group, noise included), tgsignal keeps each group's trade messages (calls, follow-ups, trade context, refused/disputed; `model.TGTradeVerdict`) in `tgsignal:messages:<chat>` (500, `model.TGHistoryDays` = 7 days); outcomes and timelines are kept as long. `/api/telegram` adds a per-group summary (`groups`: calls in 7 days, today's, newest message) and `/api/telegram?chat=<id>` returns that group's history merged with its recent messages, which the group screen loads when opened.

**Telegram channels are managed on the dashboard** (Telegram tab → Manage). The list (`model.TGChannel`: chat id, title, strategy `TG_*`, wait-for-Active, paused) lives in Redis `tgsignal:channels`; saving (`POST /api/telegram/channels`, `Authorization: Bearer <TG_ADMIN_PIN>`, editing off without the PIN) publishes `cmd:tgchannels`. tgsignal follows the new chats at once (restarts its channel poll) and lists the account's joined channels in `tgsignal:dialogs` for the picker; stratengine creates and registers a strategy per new channel live (`TFEngine.Register` is copy-on-write), switches wait-for-Active, and refuses new calls of paused channels. A removed channel's strategy stays registered so an open trade keeps its stop. `TG_CHAT_IDS`/`STRAT_TG_CHANNELS`/`STRAT_TG_WAIT_ACTIVE` only seed the list once, when Redis has none.

**Strategies running (since Nov 26 2026): Telegram only.** `STRAT_SR_ENABLED` defaults to `false`, so NIFTY50_SR, SENSEX_SR and BANKNIFTY_SR are not registered and their loops (picker, strike ladder, SR views) do not run. The code is kept; `STRAT_SR_ENABLED=true` turns them back on. The indices stay in `INDEX_TOKEN`: Telegram calls need their ticks, candles and contracts.

## Option chain page (dashboard)

The dashboard's **Option chain** button (next to the index picker; an icon in the phone chart bar) opens the selected index's chain in a modal (a bottom sheet on phones); a picked CE/PE opens its chart beside the index chart in a resizable split, stacked index-on-top on phones (`DashboardPage.tsx`). Neither the header nor MobileNav links to `/options`; the route still exists. Each chain: nearest listed expiry, ATM ± `OPTCHAIN_STRIKES`, default 10, for every index in `INDEX_TOKEN` whether SR runs or not. stratengine's `optChainLoop` (`internal/stratengine/optchain.go`) writes only the contract list to `optchain:contracts` every minute from the instrument master: **no subscription, no broker call**. The gateway (`internal/gateway/option_data.go`) prices it on request with one Angel quote call, cached 15 s (`optchain:quote:<index>`). Clicking a CE/PE opens a chart: `GET /api/options/candles` downloads that contract's last `OPTION_HISTORY_DAYS` (7) of 1m bars once (an Angel rate-limit answer is retried after 1/2/4 s, then 503 `retry_after`; the chart retries) and keeps them in Redis `optcandles:<EXCH>:<token>` for `OPTION_HISTORY_TTL` (24h, never refreshed by later reads), and `POST /api/options/watch` (every 20 s while open) publishes `cmd:option_lease`. mdengine (`internal/mdengine/option_lease.go`) subscribes the leased contract and unsubscribes it `OPTION_LIVE_LINGER` (60s) after the last renewal, never a token stratengine subscribed (pinned). stratengine releases a Telegram call's contract one minute after the call ends (dropped, refused, entry refused, exited: `releaseTGContractLater`) with `cmd:subscribe_token` `action: "unsubscribe"`, unless another Telegram call or trade uses it or `STRAT_SR_ENABLED` is on; mdengine unpins it, forgets it for reconnects, and keeps it only while a dashboard chart lease holds it. This Redis-only, one-day cache of clicked contracts is the only option data kept; nothing option-related reaches SQLite or MEGA. `OPTCHAIN=off` stops the contract list. Leases do nothing in staging (the sim feed streams `TICK_TOKENS`), and history needs the gateway's Angel session.

## Staging vs production

`STAGING_MODE` is read in `internal/mdengine/config.go` and changes two behaviors: the market data source (`runStagingSession` with the simulated feed in `internal/marketdata/wssim/` vs `runProductionSession` against Angel One), and `MarketCloseGate` on the aggregator, which is disabled in staging so candles keep forming outside market hours.

Market-hours and holiday logic lives in `internal/markethours` (with a holiday fetcher), not inline in services.

## Note on README.md

`README.md` describes an older layout: it shows `cmd/` and `internal/` at the repo root (they are under `backend/`), lists `internal/execution` (actually `internal/orderexec`), and references `./scripts/run_dev.sh` (does not exist — use the `air_*.sh` scripts). Its env-var table and the tick→aggregator→fan-out description are still accurate. Prefer this file for structure.
