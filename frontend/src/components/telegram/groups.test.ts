import { describe, expect, it } from 'vitest';
import type { TelegramMessage } from '../../services/api';
import { buildGroups, buildTrades, groupByDay, linkedCall, llmStatus, tradeStatus, tradeTimeline } from './groups';
import type { TradeEvent } from './timeline';
import { learnText, QUIET, VERDICT } from './shared';

const at = (hms: string) => `2026-11-30T${hms}Z`;
const m = (over: Partial<TelegramMessage>): TelegramMessage => ({
    chat_id: 42, msg_id: 1, sent_at: at('04:53:22'), text: 'x', verdict: 'NOISE', ...over,
});
const ev = (event: string, detail = ''): TradeEvent => ({ time: '', event, ms: 0, detail });

describe('tradeStatus', () => {
    it('follows the events', () => {
        expect(tradeStatus([ev('ARMED'), ev('FIRST_TICK')]).label).toBe('Waiting for entry');
        expect(tradeStatus([ev('ARMED'), ev('ENTERED'), ev('FILLED')])).toEqual({ label: 'In trade', tone: 'profit', open: true });
        expect(tradeStatus([ev('ARMED'), ev('FILLED'), ev('PARTIAL_EXIT', 'TG T1 premium=120: sell 2 of 3 lots')]).label).toBe('Partly sold');
        expect(tradeStatus([ev('FILLED'), ev('PARTIAL_EXIT'), ev('EXIT', 'TG TARGET premium=132 target=132 entry=105')]).label).toBe('Closed at target');
        expect(tradeStatus([ev('FILLED'), ev('EXIT', 'TG SL premium=100 sl=103 entry=105')]).label).toBe('Stopped out');
        expect(tradeStatus([ev('FILLED'), ev('EXIT', 'dashboard exit')])).toEqual({ label: 'Closed', tone: 'warn', open: false });
        expect(tradeStatus([ev('ARMED'), ev('DROPPED')]).label).toBe('Dropped');
        expect(tradeStatus([ev('REFUSED')]).label).toBe('Refused');
    });

    it('a re-arm after a drop waits again; a later FIRST_TICK does not undo an entry', () => {
        expect(tradeStatus([ev('ARMED'), ev('DROPPED'), ev('ARMED')]).label).toBe('Waiting for entry');
        expect(tradeStatus([ev('ARMED'), ev('ENTERED'), ev('FIRST_TICK')]).label).toBe('In trade');
    });

    it('stopped out and replaced calls wait for the caller', () => {
        const stopped = [ev('ARMED'), ev('ENTERED'), ev('FILLED'), ev('EXIT', 'TG SL premium=100 sl=103 entry=105'),
            ev('ARMED', "stopped out before the caller's Active: waits for the caller's Active until 11:30")];
        expect(tradeStatus(stopped)).toEqual({ label: 'Stopped out, waiting for caller', tone: 'warn', open: true });
        expect(tradeStatus([...stopped, ev('ACTIVE')]).label).toBe('Confirmed, buying');
        expect(tradeStatus([...stopped, ev('DROPPED')]).label).toBe('Dropped');
        const replaced = [ev('ARMED'), ev('SUPERSEDED', 'replaced by call 42:9 on the same contract X')];
        expect(tradeStatus(replaced)).toEqual({ label: 'Replaced by newer call', tone: 'muted', open: false });
        expect(tradeStatus([...replaced, ev('ARMED', 'the caller replied to the replaced call'), ev('ACTIVE')]).label).toBe('Confirmed, buying');
    });

    it('uses the verdict when there is no event', () => {
        expect(tradeStatus([], 'DISAGREE').label).toBe('Not taken: readers disagree');
        expect(tradeStatus([], 'SENT').open).toBe(true);
    });
});

describe('orders that never filled', () => {
    // #5847, 22 Dec: signal above the buy limit, target reached 0.8 s later.
    const old = [ev('ARMED'), ev('ENTERED'), ev('EXIT', 'TG TARGET premium=15045 target=15000 sell=15000 entry=14000'), ev('SL_RAISED', 'T1 15000 reached: cost → stop 14000 (was 13000)')];

    it('are not trades, in old rows and new ones', () => {
        expect(tradeStatus(old)).toEqual({ label: 'Not filled', tone: 'muted', open: false });
        expect(tradeStatus([ev('ARMED'), ev('ENTERED'), ev('ENTRY_REFUSED', 'not filled: TG TARGET premium=15045 target=15000')]).label).toBe('Not filled');
        expect(tradeStatus([ev('ENTERED'), ev('ENTRY_REFUSED', 'no contract')]).label).toBe('Refused');
    });

    it('a fill makes it a trade, also one reported after the withdrawal', () => {
        expect(tradeStatus([ev('ENTERED'), ev('FILLED'), ev('EXIT', 'TG TARGET premium=15045 target=15000')]).label).toBe('Closed at target');
        expect(tradeStatus([ev('ENTERED'), ev('ENTRY_REFUSED', 'not filled: x'), ev('FILLED'), ev('EXIT', 'sold at 15000')]).label).toBe('Closed');
    });

    it('a re-armed call is judged by its own buy', () => {
        expect(tradeStatus([ev('ENTERED'), ev('EXIT', 'TG SL premium=1'), ev('ARMED', 'x'), ev('ENTERED'), ev('FILLED')]).label).toBe('In trade');
    });

    it('a confirmation in the trade changes no status', () => {
        const ok = ev('CONFIRMED_IN_TRADE', 'caller 1:9');
        expect(tradeStatus([ev('ARMED'), ev('ENTERED'), ev('FILLED'), ok]).label).toBe('In trade');
        expect(tradeStatus([ev('ARMED', 'x, waits 90m'), ev('ACTIVE', 'caller 1:9')]).label).toBe('Confirmed, buying');
    });

    it('a falling price is only a warning', () => {
        const falling = ev('PAST_FALLING', 'last 10 candles: falling from 15200, now 14400');
        expect(tradeStatus([ev('ARMED'), falling])).toEqual(tradeStatus([ev('ARMED')]));
        expect(tradeStatus([ev('ARMED'), ev('ENTERED'), ev('FILLED'), falling]).label).toBe('In trade');
    });
});

describe('llmStatus', () => {
    it('reads verdict, reason and English', () => {
        expect(llmStatus(m({ verdict: 'SENT', reason: 'armed on regex, regex + LLM agree: buy call' })).label).toBe('LLM agreed');
        expect(llmStatus(m({ verdict: 'FOLLOW_UP', reason: 'exit (local, LLM audits)' })).label).toBe('LLM checking');
        expect(llmStatus(m({ verdict: 'LLM_STALE' })).label).toBe('LLM too slow');
        expect(llmStatus(m({ verdict: 'CONTEXT', english: 'wait for it' })).label).toBe('LLM read');
        expect(llmStatus(m({ verdict: 'NOISE' })).label).toBe('Not sent to LLM');
        expect(llmStatus(m({ verdict: 'CONTEXT' })).label).toBe('Regex only');
    });
});

describe('linkedCall', () => {
    const calls = new Set([10]);
    it('prefers the field, then the summary, then a reply to a call', () => {
        expect(linkedCall(m({ call_msg_id: 10 }), calls)).toBe(10);
        expect(linkedCall(m({ summary: 'call 10: EXIT' }), calls)).toBe(10);
        expect(linkedCall(m({ reply_to: 10 }), calls)).toBe(10);
        expect(linkedCall(m({ reply_to: 99 }), calls)).toBe(0);
    });
});

describe('buildTrades', () => {
    const msgs: TelegramMessage[] = [
        // newest first, as the API sends them
        m({ msg_id: 12, verdict: 'CONTEXT', call_msg_id: 10, received_at: at('05:01:00') }),
        m({ msg_id: 10, verdict: 'SENT', edited: true, received_at: at('05:00:07'), timeline: [{ event: 'ARMED', ms: 6, ts: at('05:00:07.006') }] }),
        m({ msg_id: 11, verdict: 'FOLLOW_UP', summary: 'call 10: ACTIVATE', received_at: at('04:55:00') }),
        m({ msg_id: 10, verdict: 'SENT', received_at: at('04:53:22'), timeline: [{ event: 'ARMED', ms: 6, ts: at('05:00:07.006') }] }),
        m({ msg_id: 9, verdict: 'NOISE' }),
        m({ chat_id: 7, msg_id: 10, verdict: 'SENT' }),
    ];

    it('groups versions and linked messages per call, one chat only', () => {
        const ts = buildTrades(msgs, 42);
        expect(ts).toHaveLength(1);
        expect(ts[0].versions.map(v => !!v.edited)).toEqual([false, true]);
        expect(ts[0].context.map(c => c.msg_id)).toEqual([11, 12]);
        expect(ts[0].status.label).toBe('Waiting for entry');
    });

    it('lists followed groups with titles, trades and open counts', () => {
        const gs = buildGroups(msgs, [42, 7], { '42': 'TCI Calls' }, Date.parse(at('06:00:00')));
        expect(gs.map(g => [g.title, g.tradesToday, g.openTrades])).toEqual([['TCI Calls', 1, 1], ['Group 2', 1, 1]]);
    });

    it('takes counts and the newest message from the group history summary', () => {
        const last = m({ chat_id: 99, msg_id: 50, verdict: 'SENT', received_at: at('05:59:00') });
        const gs = buildGroups(msgs, [42, 99], {}, Date.parse(at('06:00:00')), {
            '42': { trades: 6, trades_today: 0 },
            '99': { trades: 4, trades_today: 2, last },
        });
        const byId = Object.fromEntries(gs.map(g => [g.id, g]));
        expect([byId[42].tradesToday, byId[42].trades]).toEqual([1, 6]); // recent list wins when it knows more
        expect([byId[99].tradesToday, byId[99].trades, byId[99].last?.msg_id]).toEqual([2, 4, 50]);
    });

    it('drops a removed group unless it has an open trade', () => {
        const chatter = [...msgs.filter(x => x.chat_id !== 7), m({ chat_id: 7, msg_id: 20, verdict: 'NOISE' })];
        expect(buildGroups(chatter, [42], {}, Date.parse(at('06:00:00'))).map(g => g.id)).toEqual([42]);
        expect(buildGroups(msgs, [42], {}, Date.parse(at('06:00:00'))).map(g => g.id).sort((a, b) => a - b)).toEqual([7, 42]); // chat 7 still has an open call
    });
});

describe('tradeTimeline', () => {
    it('puts call and edit rows among the events by time', () => {
        const t = buildTrades([
            m({ msg_id: 10, verdict: 'SENT', edited: true, summary: 'BUY v2', received_at: at('05:00:07'), outcome: '10:23:24 ARMED +4ms: a | 10:30:07 ARMED +6ms: b' }),
            m({ msg_id: 10, verdict: 'SENT', summary: 'BUY v1', received_at: at('04:53:22'), outcome: '10:23:24 ARMED +4ms: a | 10:30:07 ARMED +6ms: b' }),
        ], 42)[0];
        expect(tradeTimeline(t).map(e => `${e.event}:${e.detail}`)).toEqual(['CALL:BUY v1', 'ARMED:a', 'EDIT:BUY v2', 'ARMED:b']);
    });
});

describe('wait for Active status', () => {
    it('waits for the caller through a stop touch, then confirms', () => {
        const armed = ev('ARMED', 'NIFTY01DEC2625800PE above 10500 SL 10300 (REGEX_FIRST), waits 90m for Active');
        expect(tradeStatus([armed, ev('FIRST_TICK'), ev('AT_STOP_WAITING')]).label).toBe('Waiting for caller');
        expect(tradeStatus([armed, ev('ACTIVE')]).label).toBe('Confirmed, buying');
        expect(tradeStatus([armed, ev('ACTIVE'), ev('ENTERED')]).label).toBe('In trade');
    });

    it('picks the contract token and levels from the events', () => {
        const t = buildTrades([m({
            msg_id: 10, verdict: 'SENT', received_at: at('04:53:22'),
            timeline: [{ event: 'ARMED', ms: 4, ts: at('04:53:24.004'), detail: 'X above 10500 SL 10300 (REGEX_FIRST), waits 90m for Active', exchange: 'NFO', token: '45001' }],
        })], 42)[0];
        expect([t.token, t.exchange, t.levels]).toEqual(['45001', 'NFO', { entry: 10500, stop: 10300 }]);
    });

    it('shows the stop raised by a late fill', () => {
        const t = buildTrades([m({
            msg_id: 10, verdict: 'SENT', received_at: at('04:53:22'),
            timeline: [
                { event: 'ARMED', ms: 4, ts: at('04:53:24.004'), detail: 'X above 10500 SL 10300 (REGEX_FIRST), waits 90m for Active' },
                { event: 'LATE_FILL', ms: 9, ts: at('04:55:00.000'), detail: 'fill 10900 is 400 above entry 10500: stop 10300→10700, T1 12000→12400' },
            ],
        })], 42)[0];
        expect(t.levels).toEqual({ entry: 10500, stop: 10700 });
    });

    it('keeps the stop on a late fill', () => {
        const t = buildTrades([m({
            msg_id: 10, verdict: 'SENT', received_at: at('04:53:22'),
            timeline: [
                { event: 'ARMED', ms: 4, ts: at('04:53:24.004'), detail: 'X above 16000 SL 14500 (REGEX_FIRST), waits 90m for Active' },
                { event: 'LATE_FILL', ms: 9, ts: at('04:55:00.000'), detail: 'fill 16386 is 386 above entry 16000: stop 14500 unchanged, targets unchanged [17500]' },
            ],
        })], 42)[0];
        expect(t.levels).toEqual({ entry: 16000, stop: 14500 });
    });

    it('shows the stop moved by a buy below the stop', () => {
        const t = buildTrades([m({
            msg_id: 10, verdict: 'SENT', received_at: at('04:53:22'),
            timeline: [
                { event: 'ARMED', ms: 4, ts: at('04:53:24.004'), detail: 'X above 25000 SL 24000 (REGEX_FIRST), waits 90m for Active' },
                { event: 'REBASED', ms: 9, ts: at('04:55:00.000'), detail: 'Active at premium 22670, at or below stop 24000: stop 24000→21670 (same distance from entry 25000)' },
                { event: 'REBASED', ms: 9, ts: at('04:55:01.000'), detail: 'filled at 22700: stop 21700, targets [26000]' },
            ],
        })], 42)[0];
        expect(t.levels).toEqual({ entry: 25000, stop: 21700 });
    });
});

describe('raised stop', () => {
    it('follows SL_RAISED from the trail and the caller', () => {
        const t = buildTrades([m({
            msg_id: 10, verdict: 'SENT', received_at: at('04:53:22'),
            timeline: [
                { event: 'ARMED', ms: 4, ts: at('04:53:24.004'), detail: 'X above 12000 SL 10000 (REGEX_FIRST), waits 90m' },
                { event: 'SL_RAISED', ms: 9, ts: at('04:55:00.000'), detail: 'trail 10 pts below best 13200 → stop 12200 (was 12000)' },
            ],
        })], 42)[0];
        expect(t.levels).toEqual({ entry: 12000, stop: 12200 });
        const u = buildTrades([m({
            msg_id: 10, verdict: 'SENT', received_at: at('04:53:22'),
            timeline: [
                { event: 'ARMED', ms: 4, ts: at('04:53:24.004'), detail: 'X above 12000 SL 10000 (REGEX_FIRST), waits 90m' },
                { event: 'SL_RAISED', ms: 9, ts: at('04:55:00.000'), detail: 'caller 1:12: stop 10000 → 11000' },
            ],
        })], 42)[0];
        expect(u.levels?.stop).toBe(11000);
    });
});

describe('groupByDay', () => {
    it('splits trades by IST day, newest day first, undated last', () => {
        const trade = (msgId: number, sent: string) => ({ msgId, versions: [m({ msg_id: msgId, sent_at: sent })] }) as unknown as Parameters<typeof groupByDay>[0][number];
        const days = groupByDay([
            trade(5, '2026-11-30T23:30:00Z'), // 05:00 IST, Dec 1
            trade(4, '2026-11-30T04:00:00Z'),
            trade(3, '2026-11-30T03:00:00Z'),
            trade(2, 'bad'),
            trade(1, '2026-11-29T05:00:00Z'),
        ]);
        expect(days.map(d => d.day)).toEqual(['2026-12-01', '2026-11-30', '2026-11-29', '']);
        expect(days[1].trades.map(t => t.msgId)).toEqual([4, 3]);
    });
});

describe('ambiguous exit', () => {
    it('is a warning, not a quiet verdict', () => {
        expect(llmStatus(m({ verdict: 'AMBIGUOUS_EXIT' })).tone).toBe('warn');
        expect(VERDICT.AMBIGUOUS_EXIT?.tone).toBe('loss');
        expect(QUIET.has('AMBIGUOUS_EXIT')).toBe(false);
    });
});

describe('typed exit kind', () => {
    const exit = (exit_kind: string, detail: string) => [ev('FILLED'), { ...ev('EXIT', detail), stage: { event: 'EXIT', ms: 0, exit_kind } }];
    it('wins over the reason text', () => {
        expect(tradeStatus(exit('target', 'reworded')).label).toBe('Closed at target');
        expect(tradeStatus(exit('stop', 'reworded')).label).toBe('Stopped out');
        expect(tradeStatus(exit('caller', 'said TARGET done')).label).toBe('Closed');
    });
});

describe('late exit', () => {
    it('is a warning, not a quiet verdict', () => {
        expect(llmStatus(m({ verdict: 'LATE_EXIT' }))).toEqual({ label: 'Exit came too late', tone: 'warn' });
        expect(VERDICT.LATE_EXIT?.tone).toBe('loss');
        expect(QUIET.has('LATE_EXIT')).toBe(false);
    });
});

describe('learnText', () => {
    it('counts learnt phrases', () => {
        expect(learnText({ learned: 3, candidates: 12, rejected: 1 })).toBe('3 learned · 12 learning · 1 demoted');
        expect(learnText({ learned: 0, candidates: 2, rejected: 0 })).toBe('0 learned · 2 learning');
    });
});
