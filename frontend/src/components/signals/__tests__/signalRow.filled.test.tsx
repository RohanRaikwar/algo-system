import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { SignalRow } from '../SignalRow';
import type { SignalRecord } from '../../../types/signal';

const exit: SignalRecord = {
    id: 1, strategy: 'TG_A', action: 'EXIT', side: 'CALL', token: '99919000', exchange: 'BSE',
    reason: 'TG CALLER CANCEL', ema_values: '', candle_ts: '', created_at: '2026-12-03T07:52:57Z',
    price: 3200, fno_token: '822401', fno_symbol: 'SENSEX26D0383600CE',
};

const row = (s: SignalRecord) => renderToStaticMarkup(<table><tbody><SignalRow signal={s} entryPrice={3815} /></tbody></table>);

describe('SignalRow fill mark', () => {
    it('tags an unfilled trade and shows no P&L', () => {
        const html = row({ ...exit, filled: false });
        expect(html).toContain('Not filled');
        expect(html).not.toContain('entry ₹');
    });
    it('shows P&L for a filled or unknown trade', () => {
        for (const filled of [true, undefined]) {
            const html = row({ ...exit, filled });
            expect(html).not.toContain('Not filled');
            expect(html).toContain('entry ₹');
        }
    });
});
