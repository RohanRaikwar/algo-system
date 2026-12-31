// ── WebSocket Message Types ──

export interface WSEnvelope {
    type?: string;        // 'metrics' | 'pong' | 'config_update' | 'SNAPSHOT' | 'LIVE' | 'ERROR' | 'signal'
    channel?: string;     // e.g. 'pub:candle:60s:NSE:99926000'
    data?: unknown;
    ts?: string;
    // metrics fields
    metrics?: SystemMetrics;
    marketOpen?: boolean;
    marketStatus?: string;
    // pong fields
    ping?: number;
    // config_update fields
    entries?: Array<{ name: string; tf: number; color?: string }>;
    // SNAPSHOT fields
    reqId?: string;
    symbol?: string;
    tf?: number;
    candles?: SnapshotCandle[];
    indicators?: Record<string, SnapshotIndPoint[]>;
    analystState?: import('./analyst').MarketStateEvent;
    analystLevels?: import('./analyst').LevelUpdateEvent;
    analystBreakout?: import('./analyst').BreakoutEvent;
    // SNAPSHOT full-state for resync; liveSeqs = their channel_seq (0 = unknown)
    orders?: unknown;
    pnl?: unknown;
    refused?: unknown; // today's blocked entries (pub:refused)
    liveSeqs?: Record<string, number>;
    // SNAPSHOT: recent pub:signal envelopes (with channel_seq), oldest first
    signals?: unknown[];
    // LIVE fields
    candle?: SnapshotCandle;
    // ERROR fields
    error?: string;
    // Sequence fields for gap detection
    seq?: number;
    channel_seq?: number;
    // Gateway seq epoch (on data envelopes, SNAPSHOT and 'hello'); seqs only compare within one epoch
    epoch?: string;
    // 'hello' fields
    reason?: string;
}

/** mdengine market-data pipeline stats. */
export interface PipelineSnapshot {
    ticks_total: number;
    candles_total: number;
    dropped_ticks: number;
    late_ticks: number;
    stale_candles_rejected: number;
    ws_reconnects: number;
    feed_seq_gaps: number;
    feed_stale_alerts: number;
    feed_conns_up?: number;     // Angel feed sockets open (absent from older mdengine builds)
    feed_conns_wanted?: number; // Angel feed sockets configured
    candle_lag_sec: number;
    watermark_delay_sec: number;
    market_open: boolean;
    updated_at: string;
}

/** indengine stats. */
export interface IndicatorSnapshot {
    indicators_total: number;
    updated_at: string;
}

/** stratengine order-path guards. */
export interface OrderSnapshot {
    cb_state: number;     // 0=closed, 1=open, 2=half-open
    cb_failures: number;
    rl_count: number;
    rl_max: number;
    /** Broker order-status socket; absent from older stratengine builds. */
    order_ws?: OrderWSSnapshot;
    /** How long Angel took to answer recent real orders; absent from older builds. */
    place_ack?: PlaceAckSnapshot;
    /** An Angel order session is attached (real orders possible). Absent from older builds. */
    live_armed?: boolean;
    /** Armed and the dashboard Real orders switch is on. */
    real_on?: boolean;
    /** The Angel login is in progress. */
    arming?: boolean;
    /** Why arming failed ('' / absent = no error). */
    arm_error?: string;
    /** The server holds Angel credentials, so real orders can be armed. */
    can_arm?: boolean;
    /** The address real orders leave from; absent from older builds. */
    server_ip?: ServerIPSnapshot;
    /** Lots per trade of every index; absent from older builds. */
    lots?: LotSetting[];
    updated_at: string;
}

/** One index's lots per trade, with the lot size of its nearest expiry. */
export interface LotSetting {
    index: string;
    lots: number;
    lot_size?: number; // absent = unknown
    expiry?: string;   // YYYY-MM-DD
    max_lots?: number; // exchange limit of one order; absent = unknown
}

/** The server's outgoing public IP and the one registered with Angel. */
export interface ServerIPSnapshot {
    ip: string;           // '' until the first lookup worked
    registered?: string;  // ANGEL_CLIENT_PUBLIC_IP
    previous?: string;    // before the last change
    changed_at?: string;  // RFC3339
    checked_at?: string;  // RFC3339
    error?: string;       // why the last lookup failed
    test?: ServerIPTest;  // last test with Angel
}

/** Angel's answer to a cancel of an order that does not exist. */
export interface ServerIPTest {
    result: 'accepted' | 'refused' | 'unclear';
    message: string;
    ip: string;  // the address tested
    at: string;  // RFC3339
    ms?: number; // send to answer; absent when Angel gave none
}

/** One real order's send→ack time. */
export interface PlaceAckSample {
    at: string;        // RFC3339
    direction: string; // BUY | SELL
    symbol: string;
    ms: number;
    ok: boolean;       // false: refused or failed
    /** Stages from the Telegram post that triggered the order; absent when unknown. */
    tg_lag_ms?: number;        // Telegram send → our receive (1 s resolution)
    recv_to_exec_ms?: number;  // our receive → executor start
    journal_ms?: number;
    persist_ms?: number;
    total_ms?: number;         // our receive → Angel's reply
}

/** Send→ack times of the last real orders (newest first); empty in paper mode. */
export interface PlaceAckSnapshot {
    count: number;     // accepted orders in recent
    last_ms: number;
    avg_ms: number;
    p95_ms: number;
    max_ms: number;
    avg_total_ms?: number; // our receive → Angel's reply, rows that have it
    recent: PlaceAckSample[];
}

/** Angel One order-status socket, as seen by stratengine. */
export interface OrderWSSnapshot {
    status: 'off' | 'paper' | 'connecting' | 'up' | 'down';
    since: string;        // last status change (RFC3339), '' if never
    reconnects: number;   // connects after the first
    pushes: number;       // order updates received
    last_push_at: string; // '' if none yet
    last_error: string;   // error that ended the last failed session
}

export interface ServiceHealth {
    name: string;
    status: 'up' | 'down';
    last_beat: number;
    age_ms: number;
}

export interface SystemMetrics {
    cpu_percent: number;
    cpu_cores: number;
    cpu_load_1: number;
    cpu_load_5: number;
    cpu_load_15: number;
    mem_percent: number;
    mem_used_mb: number;
    mem_total_mb: number;
    heap_alloc_mb: number;
    sys_mb: number;
    goroutines: number;
    gc_runs: number;
    uptime_sec: number;
    indicator_compute_ms?: number;
    e2e_latency_p50_ms?: number;
    e2e_latency_p95_ms?: number;
    e2e_latency_p99_ms?: number;

    e2e_latency_samples?: number;

    // Redis reachability from the gateway
    redis_ok?: boolean;
    redis_ping_ms?: number;

    // Per-process snapshots; null when that process is not reporting
    pipeline?: PipelineSnapshot | null;
    indicators?: IndicatorSnapshot | null;
    orders?: OrderSnapshot | null;

    // Service heartbeats
    services?: ServiceHealth[];
}

export interface ParsedChannel {
    type: 'indicator' | 'candle' | 'tick';
    name?: string;
    tf?: number;
    exchange?: string;
    token?: string;
}

export interface IndicatorPayload {
    name: string;
    tf: number;
    value: number;
    ts: string;
    ready: boolean;
    live?: boolean;
    exchange: string;
    token: string;
}

export interface CandlePayload {
    ts: string;
    open: number;
    high: number;
    low: number;
    close: number;
    volume: number;
    count: number;
    forming: boolean;
    exchange: string;
    token: string;
    tf: number;
}

export interface TickPayload {
    tick_ts?: string;
    ts?: string;
    price: number;
    qty: number;
    token: string;
    exchange: string;
}

// ── SUBSCRIBE Protocol Types ──

export interface SubscribeMsg {
    type: 'SUBSCRIBE';
    reqId: string;
    symbol: string;
    tf: number;
    history: { candles: number };
    indicators: IndicatorSpecMsg[];
}

export interface IndicatorSpecMsg {
    id: string;      // e.g. "smma", "ema", "sma"
    source: string;  // e.g. "close"
    params: Record<string, number>;  // e.g. { length: 21 }
    tf?: number;     // per-indicator TF override (seconds), omit to use subscription TF
}

export interface SnapshotCandle {
    ts: string;
    open: number;
    high: number;
    low: number;
    close: number;
    volume: number;
    count?: number;
}

export interface SnapshotIndPoint {
    ts: string;
    value: number;
    ready: boolean;
}

export interface UnsubscribeMsg {
    type: 'UNSUBSCRIBE';
    reqId: string;
    symbol: string;
    tf: number;
}
