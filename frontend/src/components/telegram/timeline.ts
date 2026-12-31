import type { TelegramMessage, TelegramStage } from '../../services/api';

/** Steps shown in the latency row, with their labels. Later events (stop moves, exits) stay in "Trade:". */
const STAGES: Record<string, string> = {
    ARMED: 'armed',
    REPLACED: 'armed',
    REFUSED: 'refused',
    FIRST_TICK: '1st tick',
    ENTERED: 'entered',
    FILLED: 'filled',
    ENTRY_REFUSED: 'entry refused',
    DROPPED: 'dropped',
    SUPERSEDED: 'replaced',
    PARKED: 'parked',
};

/** A duration: "450ms", "2.1s", "41s", "3m 05s". */
export function span(ms: number): string {
    if (ms < 1000) return `${Math.max(0, Math.round(ms))}ms`;
    if (ms < 10_000) return `${(ms / 1000).toFixed(1)}s`;
    if (ms < 60_000) return `${Math.round(ms / 1000)}s`;
    const s = Math.round(ms / 1000);
    return `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, '0')}s`;
}

/**
 * Telegram send → receipt. With recv_lag_ms (host clock's NTP offset taken
 * out) it is a range: Telegram's send time is whole seconds, rounded down,
 * so the true lag is between recv_lag_ms − 1s and recv_lag_ms. Older rows
 * show the raw difference.
 */
export function recvPart(m: TelegramMessage, recv: number, sent: number): string | null {
    if (m.recv_lag_ms && m.recv_lag_ms > 0) {
        const hi = m.recv_lag_ms;
        return `recv ${span(Math.max(0, hi - 1000))}–${span(hi)}`;
    }
    if (Number.isNaN(sent)) return null;
    return `recv +${span(recv - sent)}`;
}

/**
 * The call's latency steps: Telegram send → receipt (recvPart), the read,
 * then what stratengine did, each as time since receipt.
 * Empty when the message carries no stamps (older build).
 */
export function timelineParts(m: TelegramMessage, stages: TelegramStage[] = m.timeline ?? []): string[] {
    const parts: string[] = [];
    const recv = m.received_at ? Date.parse(m.received_at) : NaN;
    const sent = Date.parse(m.sent_at);
    if (!Number.isNaN(recv) && new Date(recv).getFullYear() >= 2000) {
        const rp = recvPart(m, recv, sent);
        if (rp) parts.push(rp);
        if (m.read_ms) parts.push(`read ${span(m.read_ms)}`);
    }
    const seen = new Set<string>();
    for (const st of stages) {
        const label = STAGES[st.event];
        if (!label || st.ms <= 0 || seen.has(label)) continue;
        seen.add(label);
        parts.push(`${label} +${span(st.ms)}`);
    }
    return parts;
}

/** IST is UTC+5:30 with no daylight saving. */
const IST_OFFSET_MS = 5.5 * 3600_000;

/** "10:23:24.512" in IST; "" for a bad or zero time. */
export function clock(ts?: string): string {
    const t = ts ? Date.parse(ts) : NaN;
    if (Number.isNaN(t) || new Date(t).getFullYear() < 2000) return '';
    return new Date(t + IST_OFFSET_MS).toISOString().slice(11, 23);
}

/** Seconds since IST midnight. */
function istSecondOfDay(t: number): number {
    const s = Math.floor((t + IST_OFFSET_MS) / 1000);
    return ((s % 86400) + 86400) % 86400;
}

/** One trade event shown inside a message bubble. */
export interface TradeEvent {
    /** "10:23:24.512" (structured) or "10:23:24" (older rows). */
    time: string;
    event: string;
    /** ms after receipt, 0 = unknown. */
    ms: number;
    detail: string;
    /** The structured stage, when the event came from one. */
    stage?: TelegramStage;
}

const OUTCOME_RE = /^(\d\d:\d\d:\d\d) (\S+)(?: \+(\d+)ms)?(?:: ([\s\S]*))?$/;

/** Parses the older "15:04:05 EVENT +12ms: detail | …" outcome string. */
export function parseOutcome(outcome?: string): TradeEvent[] {
    if (!outcome) return [];
    const out: TradeEvent[] = [];
    for (const raw of outcome.split(' | ')) {
        const part = raw.trim();
        if (!part) continue;
        const m = OUTCOME_RE.exec(part);
        if (m) out.push({ time: m[1], event: m[2], ms: m[3] ? Number(m[3]) : 0, detail: m[4] ?? '' });
        else out.push({ time: '', event: 'NOTE', ms: 0, detail: part });
    }
    return out;
}

function hmsSeconds(hms: string): number {
    const [h, m, s] = hms.split(':').map(Number);
    return h * 3600 + m * 60 + s;
}

/**
 * The trade events of one version of a message. An edited call shares its
 * key (chat:msg) with the original, so the stored events cover every
 * version; each version keeps those from its receipt (`from`, ms) until
 * the next version's receipt (`until`). Either bound may be missing.
 * Structured stages (with ts) win; older rows fall back to the outcome
 * string, split by its whole-second clock.
 */
export function tradeEvents(m: TelegramMessage, from?: number, until?: number): TradeEvent[] {
    const inWindow = (t: number) => (from === undefined || t >= from) && (until === undefined || t < until);
    const stamped = (m.timeline ?? []).filter(st => st.ts && !Number.isNaN(Date.parse(st.ts)));
    if (stamped.length > 0) {
        return stamped
            .filter(st => inWindow(Date.parse(st.ts!)))
            .sort((a, b) => Date.parse(a.ts!) - Date.parse(b.ts!))
            .map(st => ({ time: clock(st.ts), event: st.event, ms: st.ms, detail: st.detail ?? '', stage: st }));
    }
    const lo = from === undefined ? undefined : istSecondOfDay(from);
    const hi = until === undefined ? undefined : istSecondOfDay(until);
    return parseOutcome(m.outcome).filter(e => {
        if (!e.time) return from === undefined; // undated note: oldest version
        const s = hmsSeconds(e.time);
        return (lo === undefined || s >= lo) && (hi === undefined || s < hi);
    });
}

/** The stages of one version, for its latency row. */
export function versionStages(m: TelegramMessage, from?: number, until?: number): TelegramStage[] {
    const all = m.timeline ?? [];
    if (!all.some(st => st.ts)) return from === undefined ? all : [];
    return all.filter(st => {
        const t = st.ts ? Date.parse(st.ts) : NaN;
        return !Number.isNaN(t) && (from === undefined || t >= from) && (until === undefined || t < until);
    });
}

export type EventTone = 'profit' | 'loss' | 'warn' | 'accent' | 'muted';

/** Colour of an event row's dot. */
export function eventTone(event: string): EventTone {
    if (event === 'AT_STOP_WAITING' || event === 'NO_PRICE_CHECK' || event === 'LEVELS_MISSING') return 'warn';
    if (event === 'PARKED' || event === 'PAST_CHECK' || event === 'CONFIRMED_IN_TRADE' || event === 'LEVELS_READY') return 'accent';
    if (event === 'PAST_FALLING') return 'warn';
    if (/^(ENTERED|FILLED|TARGET|T\d|BOOKED)/.test(event)) return 'profit';
    if (/(REFUSED|DROPPED|STOP|SL_HIT|ERROR|FAILED|REJECT)/.test(event)) return 'loss';
    if (/^(EXIT|PARTIAL_EXIT|CLOSED)/.test(event)) return 'warn';
    if (/^(ARMED|REPLACED|ACTIVE|FIRST_TICK|SL_)/.test(event)) return 'accent';
    return 'muted';
}

/** IST calendar day "2026-11-30", for day separators. */
export function istDay(ts: string): string {
    const t = Date.parse(ts);
    if (Number.isNaN(t)) return '';
    return new Date(t + IST_OFFSET_MS).toISOString().slice(0, 10);
}
