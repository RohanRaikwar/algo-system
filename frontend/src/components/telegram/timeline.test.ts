import { describe, expect, it } from 'vitest';
import type { TelegramMessage } from '../../services/api';
import { clock, eventTone, istDay, parseOutcome, span, timelineParts, tradeEvents, versionStages } from './timeline';

const base: TelegramMessage = {
    chat_id: 1, msg_id: 2, sent_at: '2026-10-27T04:30:00Z', text: 'BUY NIFTY 24500 CE', verdict: 'SENT',
};

describe('span', () => {
    it('formats durations', () => {
        expect(span(450)).toBe('450ms');
        expect(span(2140)).toBe('2.1s');
        expect(span(41_300)).toBe('41s');
        expect(span(185_000)).toBe('3m 05s');
    });
});

describe('timelineParts', () => {
    it('shows the clock-corrected receipt as a 1s range', () => {
        const at = { ...base, received_at: '2026-10-27T04:30:01.400Z' };
        expect(timelineParts({ ...at, recv_lag_ms: 1400 })[0]).toBe('recv 400ms–1.4s');
        expect(timelineParts({ ...at, recv_lag_ms: 600 })[0]).toBe('recv 0ms–600ms');
        expect(timelineParts(at)[0]).toBe('recv +1.4s'); // older row: raw
    });

    it('is empty without stamps', () => {
        expect(timelineParts(base)).toEqual([]);
    });

    it('lists receipt, read and the entry steps once each', () => {
        const m: TelegramMessage = {
            ...base,
            received_at: '2026-10-27T04:30:00.700Z',
            read_ms: 1800,
            timeline: [
                { event: 'ARMED', ms: 1900 },
                { event: 'FIRST_TICK', ms: 2600 },
                { event: 'SL_RAISED', ms: 30_000 },
                { event: 'ENTERED', ms: 41_000 },
                { event: 'FILLED', ms: 41_300 },
                { event: 'REPLACED', ms: 50_000 },
            ],
        };
        expect(timelineParts(m)).toEqual([
            'recv +700ms', 'read 1.8s', 'armed +1.9s', '1st tick +2.6s', 'entered +41s', 'filled +41s',
        ]);
    });
});

describe('clock', () => {
    it('shows IST with milliseconds', () => {
        expect(clock('2026-11-30T04:53:24.512Z')).toBe('10:23:24.512');
        expect(clock('0001-01-01T00:00:00Z')).toBe('');
        expect(clock(undefined)).toBe('');
    });
});

describe('istDay', () => {
    it('rolls over at IST midnight', () => {
        expect(istDay('2026-11-29T18:29:59Z')).toBe('2026-11-29');
        expect(istDay('2026-11-29T18:30:00Z')).toBe('2026-11-30');
    });
});

describe('parseOutcome', () => {
    it('splits the older outcome string', () => {
        expect(parseOutcome('10:23:24 ARMED +4ms: NIFTY above 10500 | 10:23:46 DROPPED: expired | odd')).toEqual([
            { time: '10:23:24', event: 'ARMED', ms: 4, detail: 'NIFTY above 10500' },
            { time: '10:23:46', event: 'DROPPED', ms: 0, detail: 'expired' },
            { time: '', event: 'NOTE', ms: 0, detail: 'odd' },
        ]);
    });
});

describe('tradeEvents', () => {
    // #2672 sent 10:23:22, edited 10:30:07 (IST); both share one call key.
    const editAt = Date.parse('2026-11-30T05:00:07.000Z');
    const firstAt = Date.parse('2026-11-30T04:53:22.700Z');

    it('splits structured stages between the original and the edit', () => {
        const m: TelegramMessage = {
            ...base,
            timeline: [
                { event: 'ARMED', ms: 4, ts: '2026-11-30T04:53:24.004Z', detail: 'first' },
                { event: 'DROPPED', ms: 22833, ts: '2026-11-30T04:53:46.833Z' },
                { event: 'ARMED', ms: 6, ts: '2026-11-30T05:00:07.006Z', detail: 'second' },
            ],
        };
        const orig = tradeEvents(m, firstAt, editAt);
        expect(orig.map(e => [e.time, e.event])).toEqual([['10:23:24.004', 'ARMED'], ['10:23:46.833', 'DROPPED']]);
        const edit = tradeEvents(m, editAt);
        expect(edit.map(e => [e.time, e.event, e.detail])).toEqual([['10:30:07.006', 'ARMED', 'second']]);
        expect(versionStages(m, editAt).map(s => s.ms)).toEqual([6]);
    });

    it('splits the older outcome string by its clock', () => {
        const m: TelegramMessage = {
            ...base,
            outcome: '10:23:24 ARMED +4ms: a | 10:23:46 DROPPED +22833ms: b | 10:30:07 ARMED +6ms: c',
        };
        expect(tradeEvents(m, firstAt, editAt).map(e => e.detail)).toEqual(['a', 'b']);
        expect(tradeEvents(m, editAt).map(e => e.detail)).toEqual(['c']);
        expect(tradeEvents(m).length).toBe(3);
    });
});

describe('eventTone', () => {
    it('colours events', () => {
        expect(eventTone('FILLED')).toBe('profit');
        expect(eventTone('DROPPED')).toBe('loss');
        expect(eventTone('ARMED')).toBe('accent');
        expect(eventTone('EDIT_IGNORED')).toBe('muted');
    });
});
