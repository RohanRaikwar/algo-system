# Architecture

A Telegram-signal-driven Indian index-options trading system. Go backend, React/Vite
frontend. Five long-running services plus support binaries; **Redis is the only
inter-service bus**.

> `CLAUDE.md` at the repo root is the detailed source of truth (order-safety rules,
> Telegram parsing, exit policy). This file is the high-level map. `README.md` is
> stale — prefer `CLAUDE.md` and this doc for structure.

## Overview

- Market data comes from Angel One over WebSocket.
- The system trades **Telegram calls only** (the old SR strategies were removed).
  Indices stay wired in because calls need their ticks, candles and contracts.
- Money is tracked as `int64` paise end to end. No `float64` in the money path.
- Processes never share memory; every cross-service path is a Redis channel or key.

## Repo layout

| Path | What |
|---|---|
| `backend/` | Go module `trading-systemv1`. Code lives under `backend/` but imports are `trading-systemv1/internal/...`. Run Go commands from here. |
| `backend/cmd/` | Deployed binaries (one per service) + support binaries. |
| `backend/cmd/tools/` | One-off diagnostic tools (`listorders`, `tghistory`, `tglexicon`, `sensexcheck`, …). |
| `backend/internal/` | All application packages. |
| `backend/config/` | JSON config (e.g. `exitpolicy.json`). |
| `frontend/` | Vite/React dashboard. |
| `scripts/` | `air_*.sh` run scripts and helpers. |
| `deploy/` | Deploy + latency notes (`LATENCY.md`). |

## Service diagram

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

Telegram ──▶ tgsignal ──▶ Redis Streams ──▶ stratengine
                          (stream:tgevents)
```

The Telegram path in detail (message reading, call lifecycle, failure behaviour):
[`docs/telegram-architecture.md`](docs/telegram-architecture.md).

`api_gateway` never calls into `stratengine`. State reaches the dashboard by
`stratengine` writing a Redis key (for REST) and publishing the same payload (for
WS push); the gateway subscribes and fans out.

## Processes

| Binary (`backend/cmd/`) | Role |
|---|---|
| `mdengine` | Angel One WS ingest, tick normalization, 1s OHLC aggregation, fan-out to Redis + SQLite |
| `indengine` | Indicator computation (`:9095`) |
| `stratengine` | Strategy evaluation, order execution, portfolio and P&L tracking |
| `analyst` | Market-state and support/resistance detection |
| `api_gateway` | REST + WebSocket to the browser (`GATEWAY_ADDR`, default `:9090`) |
| `tgsignal` | Telegram ingest: regex + lexicon + LLM reading of calls/follow-ups/images |
| `llmreader` | LLM queue for tgsignal: provider keys, rate limits, failover (tgsignal reads by itself while it is down) |

Support binaries: `exitwatch`, `archiver`, `backfill` (container start).
Diagnostics under `cmd/tools/`.

## Redis bus

Channel and snapshot-key names are constants in `internal/model/channels.go`
(a test fails on any `pub:`/`cmd:`/`config:` literal elsewhere under `internal/`).

Browser-facing pub/sub (gateway forwards those in `dynamicPubSubPatterns`,
`internal/gateway/pubsub.go`):

| Pattern | Published by |
|---|---|
| `pub:tick:*` | store/redis |
| `pub:ind:*` | stratengine |
| `pub:analyst:*` | analyst |
| `pub:signal` | stratengine |
| `pub:orders` | stratengine |
| `pub:pnl` | stratengine |
| `pub:refused` | stratengine |

`pub:candle` is subscribed explicitly per configured token (`buildChannels`), not
via the pattern list. `pub:market:state`, `pub:poscontext` and all `cmd:*`/`config:*`
are internal-only. Telegram calls/follow-ups flow over Redis **Streams**
(`stream:tgevents`, field `p`), read from the last applied id
so a restart loses nothing.

A new browser channel must be added to `dynamicPubSubPatterns`, classified in
`gateway/channels_contract_test.go`, and consumed in `frontend/src/hooks/useWebSocket.ts`.

## Gateway delivery guarantees

`internal/gateway` gives per-channel monotonic sequence numbers (`channel_seq`) for
gap detection, per-channel replay ring buffers (`replay_buffer.go`) for backfill,
and `SNAPSHOT` for full resync. Clients reconnect often; any new channel should
carry a sequence number and fit this replay contract.

## Key internal packages

| Package | Role |
|---|---|
| `model` | Shared types, channel/key constants, storage ports |
| `mdengine` | Market-data ingest and 1s aggregation |
| `indengine` | Indicators |
| `stratengine` | Strategy eval, order dispatch, P&L, Telegram level sync |
| `analyst` | Market state, support/resistance |
| `gateway` | REST + WS fan-out, sequencing, replay, snapshot |
| `orderexec` | Order execution, the live-order gate, chase/resting/protection, margin, reconcile, rate limiter |
| `oms` | Order journal: state machine + ledger + SQLite audit trail |
| `tgsignal` | Telegram reading: regex, lexicon (+ self-learning), LLM scheduler, image OCR, attribution |
| `instruments` | Instrument master + strike picker |
| `underlying` | Per-index `Profile` (NIFTY/SENSEX/BANKNIFTY): token, segment, strike step, lot, expiry |
| `exitpolicy` / `exitwatch` | Exit policy config and the watcher that enforces levels |
| `markethours` | Market-hours and holiday logic |
| `store` | Redis + SQLite implementations of the storage ports |
| `portfolio` / `pnlstore` | Positions and P&L persistence |
| `circuitbreaker` | Broker-connection breaker on the order path |
| `clockcheck` | NTP offset measurement (mdengine, tgsignal) |
| `marketdata` | Feed abstractions: aggregator, TF builder, close detector, Angel WS ingest |

## Conventions that bite

- **Money is `int64` paise** (`1 INR = 100 paise`) across ticks, candles, P&L, prices.
- **Timestamps carry provenance.** `model.Tick` has `EventTS` (exchange) and `TickTS`
  (local arrival); use `Tick.CanonicalTS()`. Do not collapse them.
- **Storage through ports** (`internal/model/ports.go`): `CandleWriter`, `CandleReader`,
  etc. Business logic depends on the interface, not the concrete store.
- **Consumer-defined interfaces.** Packages define narrow interfaces where they
  consume (e.g. `orderexec.PnLTracker`), keeping `orderexec` from importing `portfolio`.

## Order safety

Real orders require **all three** conditions in `internal/orderexec/executor.go`:

```go
isRealOrderStrategy := oe.IsRealStrategy(sig.StrategyName)   // channels with the dashboard Live switch
sendReal := isRealOrderStrategy && live                      // live = oe.live && oe.sessionOK && oe.api != nil
```

Everything else falls through to paper mode with a synthetic `PAPER_*` order id.
Real entries additionally pass rate limiter, circuit breaker, daily max loss, margin
and lot sizing. Every real order is journaled through `internal/oms` (SQLite) before
it is sent. Exits are never blocked. Order-path changes are proven with fake-broker
tests (`fakeAPI` in `fakebroker_test.go`), not live runs. See `CLAUDE.md` for the full
protection, chase, resting-entry and reconcile rules.

## Multiple underlyings

`internal/underlying` holds one `Profile` per tradable index. NIFTY is primary and
keeps every pre-existing path byte-identical. SENSEX (options on BFO) and BANKNIFTY
(options on NFO, monthly expiry) are added by listing them in `INDEX_TOKEN`. Option
symbols for non-NIFTY underlyings come from the instrument master, never built by
string. Candles are built/stored only for index tokens; option ticks are published
but not stored.

## Market data source

mdengine always runs the production Angel One session (`runProductionSession` in
`internal/mdengine/session.go`); Angel One credentials are required. The
aggregator's `MarketCloseGate` is always on, so candles do not form off-hours.

## Frontend

Vite/React under `frontend/src`: `pages/` (e.g. `DashboardPage.tsx`), `components/`,
`hooks/` (`useWebSocket.ts` consumes gateway channels via `envelope.channel`
switching), `store/`, `services/`, `lib/`, `utils/`, `types/`. `frontend/.env` points
`VITE_API_URL` at the Railway deploy; `air_local.sh` runs vite with an empty
`VITE_API_URL` so the proxy sends `/api` and `/ws` to the local gateway.

## Running the stack

All from the repo root; each script runs five services under `air` live-reload and
sources its own env file:

```bash
./scripts/air_production.sh   # .env.prod,  Angel One live feed
./scripts/air_local.sh        # .env only,  live feed, paper orders, + frontend
```

Frontend runs separately (`cd frontend && npm run dev`, http://localhost:5173) except
under `air_local.sh`, which also starts it (`NO_FE=1` skips it).
