import { describe, it, expect } from 'vitest';
import { latencyVerdict, ackComparison, orderDelayVerdict } from '../brokerLatency';
import type { BrokerLatencyResult, ProbeStep } from '../../../services/api';

const step = (total: number): ProbeStep => ({ dns_ms: 1, connect_ms: 1, tls_ms: 1, ttfb_ms: 1, total_ms: total, reused: false });
function res(over: Partial<BrokerLatencyResult> = {}): BrokerLatencyResult {
    return { at: '', route: 'r', cold: step(200), reused: [], reused_min_ms: 50, reused_avg_ms: 80, reused_p95_ms: 90, reused_max_ms: 95, errors: 0, requests: 6, ...over };
}

describe('latencyVerdict', () => {
    it('is ok for a fast warm path and notes a costly cold connection', () => {
        const v = latencyVerdict(res());
        expect(v.tone).toBe('ok');
        expect(v.text).toContain('keep-warm');
    });
    it('warns between 150 and 400 ms', () => {
        expect(latencyVerdict(res({ reused_avg_ms: 200, cold: step(210) })).tone).toBe('warn');
    });
    it('is bad above 400 ms', () => {
        expect(latencyVerdict(res({ reused_avg_ms: 500 })).tone).toBe('bad');
    });
    it('is bad when nothing answered', () => {
        expect(latencyVerdict(res({ errors: 6, reused_avg_ms: 0 })).tone).toBe('bad');
    });
    it('names the stage that failed when nothing answered', () => {
        const v = latencyVerdict(res({ errors: 6, reused_avg_ms: 0, cold: { ...step(7000), error: 'TCP connect timed out' } }));
        expect(v.text).toContain('TCP connect timed out');
    });
    it('warns when some requests failed', () => {
        expect(latencyVerdict(res({ errors: 1, cold: step(90) })).tone).toBe('warn');
    });
    it('warns on slow DNS even when the warm path is fast', () => {
        const v = latencyVerdict(res({ cold: { ...step(5300), dns_ms: 5100 } }));
        expect(v.tone).toBe('warn');
        expect(v.text).toContain('DNS');
        expect(v.text).not.toContain('keep-warm');
    });
});

describe('ackComparison', () => {
    it('is null without data', () => {
        expect(ackComparison(0, 0, 70)).toBeNull();
        expect(ackComparison(120, 3, 0)).toBeNull();
    });
    it('says the connection is not the delay when acks are near the API time', () => {
        const v = ackComparison(110, 5, 70)!;
        expect(v.tone).toBe('ok');
        expect(v.text).toContain('not the delay');
    });
    it('blames Angel order handling when acks are far above the API time', () => {
        const v = ackComparison(600, 5, 70)!;
        expect(v.tone).toBe('warn');
        expect(v.text).toContain("Angel's order handling");
    });
});

describe('orderDelayVerdict', () => {
    it('is null without trigger timing', () => {
        expect(orderDelayVerdict({ ms: 80 })).toBeNull();
    });
    it('names Telegram when it is the largest stage', () => {
        const v = orderDelayVerdict({ tg_lag_ms: 900, recv_to_exec_ms: 5, journal_ms: 2, persist_ms: 3, ms: 70 });
        expect(v?.text).toContain('Telegram to our server');
        expect(v?.tone).toBe('bad');
    });
    it('names Angel when its reply is the largest', () => {
        const v = orderDelayVerdict({ tg_lag_ms: 100, recv_to_exec_ms: 5, journal_ms: 2, persist_ms: 3, ms: 350 });
        expect(v?.text).toContain("Angel's reply");
        expect(v?.tone).toBe('warn');
    });
    it('says fast when nothing is slow', () => {
        expect(orderDelayVerdict({ tg_lag_ms: 120, recv_to_exec_ms: 8, journal_ms: 2, persist_ms: 3, ms: 60 })?.tone).toBe('ok');
    });
});
