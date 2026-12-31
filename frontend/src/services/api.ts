import { authFetch } from './authFetch';
import type { AppConfig, CandleOut, IndPoint, IndicatorEntry } from '../types/api';

const BASE = import.meta.env.VITE_API_URL || '';

export async function fetchConfig(): Promise<AppConfig> {
    const res = await authFetch(`${BASE}/api/config`);
    if (!res.ok) throw new Error('Config fetch failed');
    return res.json();
}

/** Fetch per-TF active indicator config from backend */
export async function fetchActiveConfig(): Promise<Record<number, IndicatorEntry[]>> {
    const res = await authFetch(`${BASE}/api/indicators/active`);
    if (!res.ok) throw new Error('Active config fetch failed');
    const data = await res.json();
    // Support both old format {entries:[...]} and new format {byTF:{60:[...],...}}
    if (data.byTF) return data.byTF;
    // Legacy: flat entries array — group by TF
    if (data.entries) {
        const byTF: Record<number, IndicatorEntry[]> = {};
        for (const e of data.entries) {
            if (!byTF[e.tf]) byTF[e.tf] = [];
            byTF[e.tf].push(e);
        }
        return byTF;
    }
    return {};
}

/** Save per-TF active indicator config to backend */
export async function saveActiveConfig(byTF: Record<number, IndicatorEntry[]>): Promise<void> {
    // Send as flat entries array for backward compat with current backend
    const entries: IndicatorEntry[] = [];
    for (const tf of Object.keys(byTF)) {
        for (const e of byTF[Number(tf)]) {
            entries.push({ ...e, tf: Number(tf) });
        }
    }
    const res = await authFetch(`${BASE}/api/indicators/active`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ entries }),
    });
    if (!res.ok) throw new Error('Failed to save config');
}

export async function fetchCandles(
    tf: number, token: string, limit: number, before?: string
): Promise<CandleOut[]> {
    let url = `${BASE}/api/candles?tf=${tf}&token=${encodeURIComponent(token)}&limit=${limit}`;
    if (before) url += `&before=${encodeURIComponent(before)}`;
    const res = await authFetch(url);
    if (!res.ok) return [];
    const data = await res.json();
    return Array.isArray(data) ? data : [];
}

export async function fetchIndicatorHistory(
    name: string, tf: number, token: string, limit: number, before?: string
): Promise<IndPoint[]> {
    let url = `${BASE}/api/indicators/history?name=${encodeURIComponent(name)}&tf=${tf}&token=${encodeURIComponent(token)}&limit=${limit}`;
    if (before) url += `&before=${encodeURIComponent(before)}`;
    const res = await authFetch(url);
    if (!res.ok) return [];
    const data = await res.json();
    return Array.isArray(data) ? data : [];
}

export async function fetchSignals(limit = 50, strategy?: string): Promise<import('../types/signal').SignalRecord[]> {
    let url = `${BASE}/api/signals?limit=${limit}`;
    if (strategy) url += `&strategy=${encodeURIComponent(strategy)}`;
    const res = await authFetch(url);
    if (!res.ok) return [];
    const data = await res.json();
    return Array.isArray(data) ? data : [];
}

export interface PnLSummary {
    realized_pnl: number;
    total_trades: number;
    wins: number;
    losses: number;
    win_rate: number;
    largest_win: number;
    largest_loss: number;
    open_positions: number;
    total_exposure: number;
    ts?: string;
}

export async function fetchPnLSummary(): Promise<PnLSummary> {
    const res = await authFetch(`${BASE}/api/pnl`);
    if (!res.ok) return { realized_pnl: 0, total_trades: 0, wins: 0, losses: 0, win_rate: 0, largest_win: 0, largest_loss: 0, open_positions: 0, total_exposure: 0 };
    return res.json();
}

export interface DailyPnLItem {
    date: string;
    pnl: number;
    trades: number;
    wins: number;
    losses: number;
    win_rate: number;
    largest_win: number;
    largest_loss: number;
}

export interface DailyPnLResponse {
    days: number;
    items: DailyPnLItem[];
    ts?: string;
}

export interface DailyCompletedOrder {
    strategy: string;
    side: string;
    exchange: string;
    token: string;
    instrument: string;
    /** Traded option, e.g. NIFTY06OCT2622500PE; absent for older journal rows */
    fno_symbol?: string;
    qty: number;
    entry_price: number;
    exit_price: number;
    realized_pnl: number;
    entry_time: string;
    exit_time: string;
    /** Exit signal reason (P&L ledger rows only) */
    exit_reason?: string;
    /** Broker fill, not paper (P&L ledger rows only) */
    real?: boolean;
}

export interface DailyOrdersGroup {
    date: string;
    pnl: number;
    trades: number;
    orders: DailyCompletedOrder[];
}

export interface DailyOrdersResponse {
    days: number;
    items: DailyOrdersGroup[];
    ts?: string;
}

export async function fetchDailyPnL(days = 30, strategy?: string): Promise<DailyPnLResponse> {
    let url = `${BASE}/api/pnl/daily?days=${days}`;
    if (strategy) url += `&strategy=${encodeURIComponent(strategy)}`;
    const res = await authFetch(url);
    if (!res.ok) return { days, items: [] };
    const data = await res.json();
    return {
        days: typeof data.days === 'number' ? data.days : days,
        items: Array.isArray(data.items) ? data.items : [],
        ts: data.ts,
    };
}

export async function fetchDailyOrders(days = 30, strategy?: string): Promise<DailyOrdersResponse> {
    let url = `${BASE}/api/orders/daily?days=${days}`;
    if (strategy) url += `&strategy=${encodeURIComponent(strategy)}`;
    const res = await authFetch(url);
    if (!res.ok) return { days, items: [] };
    const data = await res.json();
    return {
        days: typeof data.days === 'number' ? data.days : days,
        items: Array.isArray(data.items) ? data.items : [],
        ts: data.ts,
    };
}

// Account Balance & Orders (Angel One Integration)
export interface AccountBalance {
    available_balance: number;
    used_margin: number;
    total_balance: number;
    net_available: number;
    last_updated: string;
}

export interface LastOrder {
    id: string;
    strategy: string;
    instrument: string;
    side: string;
    action: string;
    price: number;
    qty: number;
    status: string;
    created_at: string;
}

export interface LastOrdersResponse {
    orders: LastOrder[];
}

export interface UserProfile {
    status?: boolean;
    message?: string;
    data?: {
        clientcode: string;
        name: string;
        email: string;
        mobileno: string;
        exchanges: string[];
        products: string[];
        lastlogintime: string;
        broker?: string;
    };
}

export async function fetchAccountBalance(): Promise<AccountBalance> {
    const res = await authFetch(`${BASE}/api/account/balance`);
    if (!res.ok) throw new Error('Failed to fetch account balance');
    return res.json();
}

export async function fetchLastOrders(limit: number = 10): Promise<LastOrdersResponse> {
    const res = await authFetch(`${BASE}/api/account/orders?limit=${limit}`);
    if (!res.ok) throw new Error('Failed to fetch last orders');
    return res.json();
}

export async function fetchUserProfile(): Promise<UserProfile> {
    const res = await authFetch(`${BASE}/api/account/profile`);
    if (!res.ok) throw new Error('Failed to fetch user profile');
    return res.json();
}


export interface SessionHealth {
    service: string;
    purpose: string;
    healthy?: boolean;
    valid?: boolean;
    age_minutes?: number;
    time_until_refresh?: string;
    circuit_breaker_open?: boolean;
    total_refreshes?: number;
    successful_refreshes?: number;
    failed_refreshes?: number;
    last_refresh?: string;
    /** Why the last login failed; empty after a good one. */
    last_error?: string;
    last_error_kind?: string;
    failing_since?: string;
    status?: string;
    message?: string;
}

export interface AllSessionsHealth {
    timestamp: string;
    sessions: {
        api_gateway: SessionHealth;
        stratengine: SessionHealth;
    };
    overall: {
        all_healthy: boolean;
        total_sessions: number;
        healthy_sessions: number;
    };
}

export async function fetchAllSessionsHealth(): Promise<AllSessionsHealth | null> {
    try {
        const res = await authFetch(`${BASE}/api/sessions/health`);
        if (!res.ok) return null;
        return res.json();
    } catch (error) {
        console.error('Failed to fetch sessions health:', error);
        return null;
    }
}

/**
 * Stored dashboard trading config (GET/POST /api/trading/config).
 * stratengine honours only `killSwitch`; the other fields are kept so a
 * POST passes the gateway's range validation, but they change nothing.
 */
export type StoredTradingConfig = Record<string, unknown> & { killSwitch: boolean; lots?: Record<string, number> };

async function errorText(res: Response): Promise<string> {
    const body = (await res.text()).trim();
    try {
        const parsed = JSON.parse(body);
        if (parsed && typeof parsed.error === 'string') return parsed.error;
    } catch { /* plain-text body from http.Error */ }
    return body || `HTTP ${res.status}`;
}

export async function fetchTradingConfig(): Promise<StoredTradingConfig> {
    const res = await authFetch(`${BASE}/api/trading/config`);
    if (!res.ok) throw new Error(await errorText(res));
    const data = await res.json();
    return { ...data, killSwitch: data?.killSwitch === true };
}

export async function saveTradingConfig(cfg: StoredTradingConfig): Promise<void> {
    const res = await authFetch(`${BASE}/api/trading/config`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(cfg),
    });
    if (!res.ok) throw new Error(await errorText(res));
}

/** Changes some settings over the ones stored now, not over what this page
 * loaded earlier: another tab may have changed the others since. */
export async function changeTradingConfig(change: Partial<StoredTradingConfig>): Promise<StoredTradingConfig> {
    const next = { ...(await fetchTradingConfig()), ...change } as StoredTradingConfig;
    await saveTradingConfig(next);
    return next;
}

/**
 * Dashboard edit of an open position (POST /api/positions/command).
 * Levels are paise; omitted levels stay as they are, -1 removes the index
 * stop, index target, index trail or premium target. index_trail is the
 * distance the index stop follows the 1m close at. For a real-order
 * strategy stratengine takes only an exit (Sell now), with the login on.
 */
export interface PositionCommand {
    strategy: string;
    side: string;
    fno_token?: string;
    action: 'set_levels' | 'exit';
    index_stop?: number;
    index_target?: number;
    index_trail?: number;
    fno_sl?: number;
    fno_target?: number;
}

export async function postPositionCommand(cmd: PositionCommand): Promise<void> {
    const res = await authFetch(`${BASE}/api/positions/command`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(cmd),
    });
    if (!res.ok) throw new Error(await errorText(res));
}

/** Asks Angel whether it takes order requests from the server's IP. Sends no
 * order; the result arrives with the order state (server_ip.test). */
export async function postIPCheck(): Promise<void> {
    const res = await authFetch(`${BASE}/api/broker/ipcheck`, { method: 'POST' });
    if (!res.ok) throw new Error(await errorText(res));
}

/* ── Telegram calls (GET /api/telegram) ─────────────────────────── */

export interface TelegramStatus {
    updated_at: string;
    telegram: {
        connected: boolean;
        user?: string;
        chats: number[];
        /** Followed chat names keyed by chat id (channels only; others missing). */
        chat_titles?: Record<string, string>;
        since?: string;
        last_message_at?: string;
        /** Channel poll budget: requests/s now (halved after a FLOOD_WAIT), intervals of channels with and without an open call, last FLOOD_WAIT. */
        poll_rps?: number;
        poll_hot_ms?: number;
        poll_cold_ms?: number;
        last_flood_at?: string;
        last_flood_sec?: number;
        last_error?: string;
    };
    llm: {
        enabled: boolean;
        model?: string;
        provider?: string;
        ok: boolean;
        last_read_at?: string;
        last_error?: string;
        reads_today: number;
        /** llmreader service: up = it reads, down = tgsignal reads by itself. */
        service?: 'up' | 'down';
        errors_today: number;
        tokens_today: number;
        avg_tokens: number;
        /** Reads waiting, by priority (exit, confirm, verify, new, audit, noise). */
        queue?: Record<string, number>;
        running?: number;
        /** Primary provider tokens left now; -1 = no budget. */
        budget_tokens?: number;
        provider_in_use?: string;
        /** LLM APIs/keys in use (the companies set up in Manage). */
        providers?: number;
        /** Per-provider health since start; sick = skipped for too many bad replies. */
        health?: { name: string; reads: number; fails: number; bad: number; avg_ms: number; hedge_wins?: number; sick?: boolean; day_tokens?: number; day_limit?: number;
            /** Requests left of the provider's daily limit; no limit = unknown. */
            day_reqs_left?: number; day_req_limit?: number;
            /** It rests until then: a limit is used up, or its key, credit or model was refused (last_error). */
            limited_until?: string; last_error?: string;
            /** Why the company cannot be used (key refused, model unknown…); tried again every minute. */
            down?: string }[];
    };
    verdicts: Record<string, number>;
    /** Today's published readings per chat id: read by code (regex) or only by the LLM. */
    reads?: Record<string, { code: number; llm: number }>;
    /** Image read of "Calls as images" channels, today. */
    images?: { ocr: boolean; ocr_today: number; dropped_today: number; queue: number };
    /** Lexicon phrases learnt from the LLM's reads, by state. */
    learn?: { learned: number; candidates: number; rejected: number };
    /** Today's trade events from the strategy engine and how long they took to reach tgsignal. */
    outcomes?: { count: number; last_lag_ms: number; max_lag_ms: number };
    /** Times today the shared call state disagreed with the one a service acts on, and the newest. */
    state_diffs?: number;
    state_diff_last?: { ts: string; service: string; call: string; have: string; want: string; event?: string };
}

/** One step of a call after it was read. ts and detail are missing on older rows. */
export interface TelegramStage {
    event: string;
    /** ms after receipt, 0 = unknown. */
    ms: number;
    ts?: string;
    detail?: string;
    /** The call's option contract, when known (live price). */
    exchange?: string;
    token?: string;
    /** EXIT only: target, stop, caller, eod, manual or other. */
    exit_kind?: string;
}

export interface TelegramMessage {
    chat_id: number;
    msg_id: number;
    reply_to?: number;
    edited?: boolean;
    sent_at: string;
    text: string;
    english?: string;
    verdict: string;
    reason?: string;
    summary?: string;
    outcome?: string;
    /** The call a follow-up or context message is about (missing on older rows). */
    call_msg_id?: number;
    /** When tgsignal got the message, and how long the regex + LLM read took. */
    received_at?: string;
    read_ms?: number;
    /** Send → receipt in ms, host clock corrected by NTP; the true lag is up to 1s less (send time is whole seconds). */
    recv_lag_ms?: number;
    /** What stratengine did with the call, ms after receipt. */
    timeline?: TelegramStage[];
}

export interface TelegramView {
    running: boolean;
    status: TelegramStatus | null;
    messages: TelegramMessage[];
    /** Each group's trade history in short (7 days), by chat id. */
    groups?: Record<string, TelegramGroupSummary>;
}

/** A group's trade history in short: calls in the history, today's, newest message. */
export interface TelegramGroupSummary {
    trades: number;
    trades_today: number;
    last?: TelegramMessage;
}

/** A followed Telegram channel (GET/POST /api/telegram/channels). */
export interface TelegramChannel {
    chat_id: number;
    title?: string;
    /** Strategy name, TG_ + A-Z 0-9 _ (filled from the title when empty). */
    strategy: string;
    /** Buy only on the caller's "Active", not when the price crosses entry. */
    wait_active: boolean;
    /** Buy when the price reaches the entry, no caller confirmation (wins over STRAT_TG_CONFIRM_ALL). */
    buy_on_price?: boolean;
    /** The channel's entry cap in paise above the call's entry; 0/absent = the per-index default. */
    entry_cap_paise?: number;
    /** Trail stop off for this channel; absent = on (STRAT_TG_TRAIL). */
    no_trail?: boolean;
    /** Keep following, take no new calls. */
    paused?: boolean;
    /** Trade next-day / BTST / "for tomorrow" calls; absent = off (refused). */
    btst?: boolean;
    /** Buy only calls whose stop loss the caller gave; absent = our default is used. */
    need_sl?: boolean;
    /** Buy only calls whose target the caller gave; absent = our default is used. */
    need_target?: boolean;
    /** Place real Angel orders for this channel; absent = paper. Needs Settings → Real orders on. */
    live?: boolean;
}

/** A channel or group the Telegram account has joined. */
export interface TelegramDialog {
    chat_id: number;
    title: string;
    channel: boolean;
}

export interface TelegramChannelsView {
    channels: TelegramChannel[];
    dialogs: TelegramDialog[];
    /** The gateway has TG_ADMIN_PIN set. */
    editable: boolean;
}

export async function fetchTelegramChannels(): Promise<TelegramChannelsView | null> {
    try {
        const res = await authFetch(`${BASE}/api/telegram/channels`);
        if (!res.ok) return null;
        return res.json();
    } catch (error) {
        console.error('Failed to fetch telegram channels:', error);
        return null;
    }
}

/** Replaces the followed channel list. Throws the gateway's message on refusal. */
export async function saveTelegramChannels(list: TelegramChannel[]): Promise<TelegramChannel[]> {
    // Edit auth is the dashboard session; authFetch attaches the session token.
    const res = await authFetch(`${BASE}/api/telegram/channels`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(list),
    });
    if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
    return (await res.json()).channels;
}

/** One LLM company (GET/POST /api/telegram/llm). The gateway never sends its key. */
export interface LLMCompany {
    /** Empty for one not saved yet. */
    id: string;
    name: string;
    url: string;
    model: string;
    /** Only sent when typed; empty keeps the saved key. */
    key?: string;
    /** Id of a saved company at the same address whose key a new one takes. */
    key_from?: string;
    /** reasoning_effort: '' = automatic. */
    reasoning?: '' | 'none' | 'low';
    /** Limits per minute and per day; none = not set. */
    rpm?: number;
    tpm?: number;
    rpd?: number;
    tpd?: number;
    off?: boolean;
    has_key?: boolean;
    key_last4?: string;
}

export interface LLMSettings {
    version: number;
    on: boolean;
    /** Minutes a company rests after a rate limit error that does not say how long. */
    rest_min: number;
    companies: LLMCompany[];
    editable: boolean;
    /** Why nothing can be saved. */
    problem?: string;
}

/** Throws the gateway's message. The first read waits for MEGA, so it can take some seconds. */
export async function fetchLLMSettings(): Promise<LLMSettings> {
    const res = await authFetch(`${BASE}/api/telegram/llm`);
    if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
    return res.json();
}

export async function saveLLMSettings(s: Pick<LLMSettings, 'version' | 'on' | 'rest_min' | 'companies'>): Promise<LLMSettings> {
    const res = await authFetch(`${BASE}/api/telegram/llm`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(s),
    });
    if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
    return res.json();
}

/** What a model read in a message (LLMResult). */
export interface LLMReading {
    english: string;
    kind: string;
    underlying: string;
    strike: number;
    option_type: string;
    trigger: string;
    sl: string;
    targets: string[] | null;
    action: string;
    new_sl: string;
    timing?: string;
}

export interface LLMTrial {
    ok: boolean;
    ms?: number;
    tokens_in?: number;
    tokens_out?: number;
    tokens?: number;
    reading?: LLMReading;
    /** The company did not take the Thinking setting: what is used instead. */
    note?: string;
    error?: string;
}

/** One message read by the company as typed or saved (by id). It uses one of its requests and trades nothing. */
export async function testLLMCompany(c: LLMCompany, text = '', onCall = false): Promise<LLMTrial> {
    const res = await authFetch(`${BASE}/api/telegram/llm/test`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ...c, text, on_call: onCall }),
    });
    if (!res.ok) return { ok: false, error: (await res.text()).trim() || `HTTP ${res.status}` };
    return res.json();
}

export interface LLMModelList {
    models: string[];
    /** The company accepted the key; false = it shows the list to anyone, so only a test read proves the key. */
    key_ok: boolean;
}

/** The models a company offers for the key typed, saved (id) or copied (key_from). Uses no tokens. */
export async function fetchLLMModels(c: Pick<LLMCompany, 'id' | 'name' | 'url' | 'key' | 'key_from'>): Promise<LLMModelList> {
    const res = await authFetch(`${BASE}/api/telegram/llm/models`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ id: c.id, name: c.name, url: c.url, key: c.key || undefined, key_from: c.key_from }),
    });
    if (!res.ok) throw new Error((await res.text()).trim() || `HTTP ${res.status}`);
    const out = await res.json();
    return { models: out.models ?? [], key_ok: !!out.key_ok };
}

/** One group's trade history (7 days) merged with its recent messages, newest first. Null on failure. */
export async function fetchTelegramChat(chat: number): Promise<TelegramView | null> {
    try {
        const res = await authFetch(`${BASE}/api/telegram?chat=${chat}`);
        if (!res.ok) return null;
        return res.json();
    } catch (error) {
        console.error('Failed to fetch telegram group history:', error);
        return null;
    }
}

/** tgsignal health and the latest group messages it read. Null if the gateway is unreachable. */
export async function fetchTelegram(): Promise<TelegramView | null> {
    try {
        const res = await authFetch(`${BASE}/api/telegram`);
        if (!res.ok) return null;
        return res.json();
    } catch (error) {
        console.error('Failed to fetch telegram view:', error);
        return null;
    }
}

// ── Dashboard session auth ──

export async function authRequired(): Promise<boolean> {
    try {
        const res = await fetch(`${BASE}/api/auth/required`);
        if (!res.ok) return false;
        const d = await res.json();
        return !!d.required;
    } catch {
        return false;
    }
}

/** Exchange the password for a session token. Throws on wrong password. */
export async function login(password: string): Promise<string> {
    const res = await fetch(`${BASE}/api/auth/login`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ password }),
    });
    if (res.status === 401) throw new Error('wrong password');
    if (!res.ok) throw new Error('login failed');
    const d = await res.json();
    return d.token as string;
}

export async function logoutSession(): Promise<void> {
    try {
        await authFetch(`${BASE}/api/auth/logout`, { method: 'POST' });
    } catch {
        /* best effort */
    }
}

/** Renew the session (slides the server TTL). Returns false when expired. */
export async function renewSession(): Promise<boolean> {
    try {
        const res = await authFetch(`${BASE}/api/auth/renew`);
        return res.ok;
    } catch {
        return false;
    }
}

export interface ProbeStep {
    dns_ms: number;
    connect_ms: number;
    tls_ms: number;
    ttfb_ms: number;
    total_ms: number;
    reused: boolean;
    status?: number;
    error?: string;
}

export interface BrokerLatencyResult {
    at: string;
    route: string;
    cold: ProbeStep;
    reused: ProbeStep[];
    reused_min_ms: number;
    reused_avg_ms: number;
    reused_p95_ms: number;
    reused_max_ms: number;
    errors: number;
    requests: number;
}

/** Last Angel latency check, null before the first one. */
export async function fetchBrokerLatency(): Promise<BrokerLatencyResult | null> {
    const res = await authFetch(`${BASE}/api/broker/latency`);
    if (!res.ok) throw new Error('Failed to read the last latency check');
    return (await res.json()).result ?? null;
}

/** Runs a read-only check of Angel's API (no orders) and returns its timings. */
export async function runBrokerLatency(): Promise<BrokerLatencyResult> {
    const res = await authFetch(`${BASE}/api/broker/latency`, { method: 'POST' });
    if (res.status === 429) throw new Error('A check ran a moment ago, wait 10 seconds');
    if (res.status === 503) throw new Error('The gateway has no Angel session');
    if (!res.ok) throw new Error('Latency check failed');
    return (await res.json()).result;
}
