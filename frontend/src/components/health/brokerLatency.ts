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
    if (okReqs <= 0) return { tone: 'bad', text: 'Angel did not answer. Orders would fail or wait.' };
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
