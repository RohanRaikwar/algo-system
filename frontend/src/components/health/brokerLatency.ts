import type { BrokerLatencyResult } from '../../services/api';

export type LatencyTone = 'ok' | 'warn' | 'bad';

/** Reused-connection average under this is a healthy order path. */
export const OK_MS = 150;
/** Above this the order path is slow. */
export const BAD_MS = 400;
/** A DNS lookup slower than this on a new connection is a problem of its own. */
export const DNS_SLOW_MS = 200;

export interface LatencyVerdict {
    tone: LatencyTone;
    text: string;
}

/** What a check means for order placement. */
export function latencyVerdict(r: BrokerLatencyResult): LatencyVerdict {
    const okReqs = r.requests - r.errors;
    if (okReqs <= 0) return { tone: 'bad', text: `Angel did not answer${r.cold.error ? ` (${r.cold.error})` : ''}. Orders would fail or wait.` };
    if (r.errors > 0 && r.reused_avg_ms === 0) return { tone: 'bad', text: 'Angel answered only the first request. Check the session and the network.' };
    const extra = Math.round(r.cold.total_ms - r.reused_avg_ms);
    let tone: LatencyTone = 'ok';
    let text = `Order path is fast: about ${Math.round(r.reused_avg_ms)} ms per request on a warm connection.`;
    if (r.reused_avg_ms > BAD_MS) {
        tone = 'bad';
        text = `Order path is slow: about ${Math.round(r.reused_avg_ms)} ms per request even on a warm connection. An order waits at least this long for the broker's answer.`;
    } else if (r.reused_avg_ms > OK_MS) {
        tone = 'warn';
        text = `Order path is a little slow: about ${Math.round(r.reused_avg_ms)} ms per request on a warm connection.`;
    }
    if (r.cold.dns_ms > DNS_SLOW_MS) {
        if (tone === 'ok') tone = 'warn';
        text += ` DNS for a new connection took ${Math.round(r.cold.dns_ms)} ms: if the warm connection drops, the next order waits that long. Check the host's DNS resolver.`;
    }
    if (r.errors > 0 && tone === 'ok') tone = 'warn';
    if (r.errors > 0) text += ` ${r.errors} of ${r.requests} requests failed.`;
    if (extra > 100 && r.cold.dns_ms <= DNS_SLOW_MS) text += ` A cold connection costs ${extra} ms more, so the keep-warm ping matters.`;
    return { tone, text };
}

/** Real orders took this many times the warm API average: Angel's order handling, not the network. */
export const ACK_SLOW_FACTOR = 3;

/**
 * Compares real orders' send→ack average with the API check's warm average:
 * a big gap means the delay is Angel's order handling (checks, exchange),
 * not our connection. Null when either side has no data.
 */
export function ackComparison(ackAvgMs: number, ackCount: number, warmAvgMs: number): LatencyVerdict | null {
    if (ackCount <= 0 || ackAvgMs <= 0 || warmAvgMs <= 0) return null;
    const ratio = ackAvgMs / warmAvgMs;
    if (ratio >= ACK_SLOW_FACTOR && ackAvgMs > OK_MS) {
        return { tone: 'warn', text: `Real orders took about ${Math.round(ackAvgMs)} ms to be accepted, ${ratio.toFixed(1)} times a plain API call. The extra time is Angel's order handling, not our connection.` };
    }
    return { tone: 'ok', text: `Real orders took about ${Math.round(ackAvgMs)} ms to be accepted, close to a plain API call (${Math.round(warmAvgMs)} ms): the connection is not the delay.` };
}

export interface OrderStages {
    tg_lag_ms?: number;
    recv_to_exec_ms?: number;
    journal_ms?: number;
    persist_ms?: number;
    ms: number; // send → Angel's reply
}

/** A stage is the main cause of a late order when it is over this and the largest. */
export const STAGE_SLOW_MS = 300;

/**
 * Names the largest stage of one real order (Telegram to server, our own
 * handling, or Angel's reply). Null when the order has no trigger timing.
 */
export function orderDelayVerdict(o: OrderStages): LatencyVerdict | null {
    if (o.recv_to_exec_ms === undefined) return null;
    const ours = (o.recv_to_exec_ms ?? 0) + (o.journal_ms ?? 0) + (o.persist_ms ?? 0);
    const stages: [string, number][] = [
        ['Telegram to our server', o.tg_lag_ms ?? 0],
        ['our own handling', ours],
        ["Angel's reply", o.ms],
    ];
    const [name, value] = stages.reduce((a, b) => (b[1] > a[1] ? b : a));
    if (value < STAGE_SLOW_MS) return { tone: 'ok', text: 'Every stage was fast.' };
    return { tone: value >= BAD_MS ? 'bad' : 'warn', text: `Most of the delay was ${name} (${Math.round(value)} ms).` };
}
