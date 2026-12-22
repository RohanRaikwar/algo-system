import type { TelegramGroupSummary, TelegramMessage } from '../../services/api';
import { armedLevels } from './humanize';
import { clock, istDay, tradeEvents, type EventTone, type TradeEvent } from './timeline';

/** Verdicts of a message that was read as a call (taken or not). */
const CALL_VERDICTS = new Set(['SENT', 'REFUSED', 'DISAGREE', 'LLM_STALE']);

/** When this version of a message arrived (ms), receipt preferred. */
export function arrivedAt(m: TelegramMessage): number {
    const recv = m.received_at ? Date.parse(m.received_at) : NaN;
    if (!Number.isNaN(recv) && new Date(recv).getFullYear() >= 2000) return recv;
    const sent = Date.parse(m.sent_at);
    return Number.isNaN(sent) ? 0 : sent;
}

export interface TradeStatus {
    label: string;
    tone: EventTone;
    /** Waiting for entry or holding: the trade can still act. */
    open: boolean;
}

/** One call from a group, with every version (edits) and its linked messages. */
export interface Trade {
    chatId: number;
    msgId: number;
    /** Versions oldest first; the last is the current text. */
    versions: TelegramMessage[];
    /** Follow-ups and context posts linked to the call, oldest first. */
    context: TelegramMessage[];
    /** All of the call's events, oldest first. */
    events: TradeEvent[];
    status: TradeStatus;
    /** The armed option contract, when the events name it (live price). */
    token?: string;
    exchange?: string;
    /** Entry and stop from the latest ARMED event, paise. */
    /** entryHigh: top of a range call ("Range 175-80"). */
    levels?: { entry: number; entryHigh?: number; stop: number };
}

export interface Group {
    id: number;
    title: string;
    /** Newest message read from the group, if any is in the list. */
    last?: TelegramMessage;
    lastAt: number;
    tradesToday: number;
    /** Calls in the group's history (7 days), 0 when unknown. */
    trades: number;
    openTrades: number;
}

/** Bought on price and stopped out: bought again only on the caller's Active or price. */
const STOPPED_WAITING = 'Stopped out, waiting for caller';
const NOT_FILLED: TradeStatus = { label: 'Not filled', tone: 'muted', open: false };

/**
 * The EXITs of buys whose order never filled (no FILLED since the ENTERED
 * before them). Rows written before stratengine reported these as
 * ENTRY_REFUSED show them as sales.
 */
export function unfilledExits(events: TradeEvent[]): Set<TradeEvent> {
    const out = new Set<TradeEvent>();
    let waiting = false;
    for (const e of events) {
        if (e.event === 'ENTERED') waiting = true;
        else if (e.event === 'FILLED' || e.event === 'PARTIAL_FILLED') waiting = false;
        else if (e.event === 'EXIT') {
            if (waiting) out.add(e);
            waiting = false;
        }
    }
    return out;
}

/**
 * Status of a call from its events, in order. A call never armed (refused
 * or not taken by the readers) gets its verdict's status.
 */
export function tradeStatus(events: TradeEvent[], verdict = 'SENT'): TradeStatus {
    let st: TradeStatus | null = null;
    const notFilled = unfilledExits(events);
    for (const e of events) {
        switch (e.event) {
            case 'ARMED':
            case 'REPLACED':
                // A re-arm (edit) after a drop or refusal waits again; it never undoes a held position.
                if (st?.label === 'Stopped out' && /waits for the caller's Active/.test(e.detail)) {
                    st = { label: STOPPED_WAITING, tone: 'warn', open: true };
                    break;
                }
                if (!st?.open || st.label === 'Waiting for entry' || st.label === 'Waiting for caller') {
                    st = / for Active$/.test(e.detail)
                        ? { label: 'Waiting for caller', tone: 'accent', open: true }
                        : { label: 'Waiting for entry', tone: 'accent', open: true };
                }
                break;
            case 'ACTIVE':
                if (!st || st.label === 'Waiting for caller' || st.label === 'Waiting for entry' || st.label === STOPPED_WAITING) st = { label: 'Confirmed, buying', tone: 'accent', open: true };
                break;
            case 'FIRST_TICK':
                if (!st) st = { label: 'Waiting for entry', tone: 'accent', open: true };
                break;
            case 'ENTERED':
            case 'PARTIAL_FILLED':
            case 'FILLED':
                st = { label: 'In trade', tone: 'profit', open: true };
                break;
            case 'PARTIAL_EXIT':
                st = { label: 'Partly sold', tone: 'profit', open: true };
                break;
            case 'EXIT':
                if (notFilled.has(e)) {
                    st = NOT_FILLED;
                    break;
                }
                {
                    // exit_kind from stratengine; events older than it are read from the reason text.
                    const kind = e.stage?.exit_kind
                        ?? (/\bTARGET\b/.test(e.detail) ? 'target' : /\bTG (SL|RAISED STOP|MANUAL STOP)\b/.test(e.detail) ? 'stop' : '');
                    if (kind === 'target') st = { label: 'Closed at target', tone: 'profit', open: false };
                    else if (kind === 'stop') st = { label: 'Stopped out', tone: 'loss', open: false };
                    else st = { label: 'Closed', tone: 'warn', open: false };
                }
                break;
            case 'SUPERSEDED':
                st = { label: 'Replaced by newer call', tone: 'muted', open: false };
                break;
            case 'DROPPED':
                st = { label: 'Dropped', tone: 'loss', open: false };
                break;
            case 'ENTRY_REFUSED':
                if (/\b(not filled|unfilled)\b/.test(e.detail)) {
                    st = NOT_FILLED;
                    break;
                }
                st = { label: 'Refused', tone: 'loss', open: false };
                break;
            case 'REFUSED':
                st = { label: 'Refused', tone: 'loss', open: false };
                break;
            case 'PARKED':
                st = { label: 'Parked for next session', tone: 'accent', open: true };
                break;
        }
    }
    if (st) return st;
    switch (verdict) {
        case 'SENT': return { label: 'Sent, no event yet', tone: 'muted', open: true };
        case 'REFUSED': return { label: 'Refused by reader', tone: 'loss', open: false };
        case 'DISAGREE': return { label: 'Not taken: readers disagree', tone: 'loss', open: false };
        case 'LLM_STALE': return { label: 'Not taken: LLM too slow', tone: 'warn', open: false };
        default: return { label: 'Read only', tone: 'muted', open: false };
    }
}

export interface LLMStatus {
    label: string;
    tone: EventTone;
}

/** How the LLM handled the message's reading (translation and check). */
export function llmStatus(m: TelegramMessage): LLMStatus {
    const reason = m.reason ?? '';
    switch (m.verdict) {
        case 'DISAGREE': return { label: 'Readers disagree', tone: 'loss' };
        case 'LLM_STALE': return { label: 'LLM too slow', tone: 'warn' };
        case 'AUDIT_DISAGREE': return { label: 'LLM disagrees', tone: 'warn' };
        case 'AMBIGUOUS_EXIT': return { label: 'Exit fits several calls', tone: 'warn' };
        case 'LATE_EXIT': return { label: 'Exit came too late', tone: 'warn' };
        case 'ERROR': return { label: 'Read error', tone: 'loss' };
    }
    if (/LLM agree/i.test(reason)) return { label: 'LLM agreed', tone: 'profit' };
    if (/LLM audits|held until the LLM/i.test(reason)) return { label: 'LLM checking', tone: 'accent' };
    if (m.english) return { label: 'LLM read', tone: 'accent' };
    if (m.verdict === 'NOISE' || m.verdict === 'SKIPPED' || m.verdict === 'OLD') return { label: 'Not sent to LLM', tone: 'muted' };
    return { label: 'Regex only', tone: 'muted' };
}

/**
 * The call a message is about: call_msg_id, else "call N:" in the summary
 * (older follow-ups), else the message it replies to when that is a call.
 */
export function linkedCall(m: TelegramMessage, calls: Set<number>): number {
    if (m.call_msg_id) return m.call_msg_id;
    const sm = /^call (\d+):/.exec(m.summary ?? '');
    if (sm) return Number(sm[1]);
    if (m.reply_to && calls.has(m.reply_to)) return m.reply_to;
    return 0;
}

/** The ids of the messages of one chat read as calls. */
function callIds(msgs: TelegramMessage[]): Set<number> {
    const ids = new Set<number>();
    for (const m of msgs) if (CALL_VERDICTS.has(m.verdict) && !m.call_msg_id) ids.add(m.msg_id);
    return ids;
}

/** The trades of one chat, newest first. `messages` may hold every chat. */
export function buildTrades(messages: TelegramMessage[], chatId: number, now = Date.now()): Trade[] {
    const msgs = messages.filter(m => m.chat_id === chatId);
    const calls = callIds(msgs);
    const byId = new Map<number, Trade>();
    for (const id of calls) byId.set(id, { chatId, msgId: id, versions: [], context: [], events: [], status: tradeStatus([]) });
    for (const m of msgs) {
        const own = byId.get(m.msg_id);
        if (own) {
            own.versions.push(m);
            continue;
        }
        const link = byId.get(linkedCall(m, calls));
        if (link) link.context.push(m);
    }
    const out: Trade[] = [];
    for (const t of byId.values()) {
        t.versions.sort((a, b) => arrivedAt(a) - arrivedAt(b));
        t.context.sort((a, b) => arrivedAt(a) - arrivedAt(b));
        const cur = t.versions[t.versions.length - 1];
        t.events = tradeEvents(cur);
        const taken = t.versions.some(v => v.verdict === 'SENT');
        t.status = tradeStatus(t.events, taken ? 'SENT' : cur.verdict);
        for (const st of cur.timeline ?? []) {
            if (st.token) {
                t.token = st.token;
                t.exchange = st.exchange;
            }
        }
        const notFilled = t.status.label === NOT_FILLED.label;
        for (const e of t.events) {
            if (e.event === 'SL_RAISED' && notFilled) continue; // nothing was held
            if ((e.event === 'LATE_FILL' || e.event === 'REBASED') && t.levels) {
                // The stop moved with a late fill or a buy below the stop.
                const m = /stop (?:\d+→)?(\d+)/.exec(e.detail.replace(/^.*?: /, ''));
                if (m) t.levels = { ...t.levels, stop: Number(m[1]) };
                continue;
            }
            if (e.event === 'SL_RAISED' && t.levels) {
                // Ladder, trail, caller or edit: "<why> → stop N (was M)" or "<why>: stop M → N".
                const m = /→ stop (\d+) \(was \d+\)$/.exec(e.detail) ?? /: stop \d+ → (\d+)$/.exec(e.detail);
                if (m) t.levels = { ...t.levels, stop: Number(m[1]) };
                continue;
            }
            if (e.event !== 'ARMED' && e.event !== 'REPLACED') continue;
            const lv = armedLevels(e.detail);
            if (lv) t.levels = lv;
        }
        // A call with no event from an earlier day did not run; do not count it open.
        if (t.events.length === 0 && istDay(cur.sent_at) !== istDay(new Date(now).toISOString())) t.status = { ...t.status, open: false };
        out.push(t);
    }
    return out.sort((a, b) => arrivedAt(b.versions[0]) - arrivedAt(a.versions[0]));
}

/**
 * The followed groups (chats list order), plus any chat seen in the
 * messages but no longer followed. Newest activity first.
 */
/** One IST day of a group's trades ("" = no date). */
export interface TradeDay {
    day: string;
    trades: Trade[];
}

/** Splits trades (newest first) into IST days, newest day first; trades
 *  with no readable date come last. Order inside a day is kept. */
export function groupByDay(trades: Trade[]): TradeDay[] {
    const byDay = new Map<string, Trade[]>();
    for (const t of trades) {
        const day = istDay(t.versions[0]?.sent_at ?? '');
        const list = byDay.get(day);
        if (list) list.push(t);
        else byDay.set(day, [t]);
    }
    return [...byDay.entries()]
        .map(([day, list]) => ({ day, trades: list }))
        .sort((a, b) => (a.day === '' ? 1 : b.day === '' ? -1 : b.day.localeCompare(a.day)));
}

export function buildGroups(
    messages: TelegramMessage[],
    chats: number[],
    titles: Record<string, string> = {},
    now = Date.now(),
    summaries: Record<string, TelegramGroupSummary> = {},
): Group[] {
    const ids = [...chats];
    for (const m of messages) if (!ids.includes(m.chat_id)) ids.push(m.chat_id);
    const today = istDay(new Date(now).toISOString());
    return ids
        .map((id, i) => {
            const msgs = messages.filter(m => m.chat_id === id);
            let last: TelegramMessage | undefined;
            for (const m of msgs) if (!last || arrivedAt(m) > arrivedAt(last)) last = m;
            const trades = buildTrades(msgs, id, now);
            // The group's history (gateway summary) knows calls that left
            // the recent list.
            const sum = summaries[String(id)];
            if (sum?.last && (!last || arrivedAt(sum.last) > arrivedAt(last))) last = sum.last;
            const recentToday = trades.filter(t => istDay(t.versions[0].sent_at) === today).length;
            return {
                id,
                title: titles[String(id)] || (i < chats.length ? `Group ${i + 1}` : `Chat ${id}`),
                last,
                lastAt: last ? arrivedAt(last) : 0,
                tradesToday: Math.max(recentToday, sum?.trades_today ?? 0),
                trades: sum?.trades ?? 0,
                openTrades: trades.filter(t => t.status.open).length,
            };
        })
        // A chat no longer followed (removed in Manage) stays listed only
        // while it has an open trade.
        .filter((g, i) => i < chats.length || g.openTrades > 0)
        .sort((a, b) => b.lastAt - a.lastAt);
}

/** A steady colour per chat, like a group member's name colour. */
export function chatHue(chat: number): number {
    let h = 0;
    for (const c of String(chat)) h = (h * 31 + c.charCodeAt(0)) % 360;
    return h;
}

/** An event's time in ms: its stage stamp, else its whole-second IST clock on `day`. */
function eventMs(e: TradeEvent, day: string): number {
    if (e.stage?.ts) return Date.parse(e.stage.ts);
    if (/^\d\d:\d\d:\d\d/.test(e.time)) return Date.parse(`${day}T${e.time.slice(0, 8)}+05:30`);
    return NaN;
}

/**
 * The trade's events with a row where each version of the call arrived
 * ("CALL" read, "EDIT" for each edit), in time order. Events without a
 * time stay at the end in their order.
 */
export function tradeTimeline(t: Trade): TradeEvent[] {
    const day = istDay(t.versions[0].sent_at);
    const rows = t.versions.map((v, i) => {
        const ts = v.received_at && arrivedAt(v) === Date.parse(v.received_at) ? v.received_at : v.sent_at;
        return {
            ev: { time: clock(ts), event: i === 0 ? 'CALL' : 'EDIT', ms: 0, detail: v.summary || v.text.split('\n')[0] } as TradeEvent,
            at: arrivedAt(v),
        };
    });
    const notFilled = unfilledExits(t.events);
    const timed = t.events.map(e => ({
        ev: notFilled.has(e) ? { ...e, event: 'ENTRY_REFUSED', detail: `not filled: ${e.detail}` } : e,
        at: eventMs(e, day),
    }));
    const dated = [...rows, ...timed.filter(r => !Number.isNaN(r.at))].sort((a, b) => a.at - b.at);
    return [...dated.map(r => r.ev), ...timed.filter(r => Number.isNaN(r.at)).map(r => r.ev)];
}
