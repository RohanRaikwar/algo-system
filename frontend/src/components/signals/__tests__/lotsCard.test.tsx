import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { LotsCard, raisedLots, readLots } from '../LotsCard';

const settings = [
    { index: 'NIFTY', lots: 1, lot_size: 65, max_lots: 27, expiry: '2027-01-05' },
    { index: 'SENSEX', lots: 1, lot_size: 20, max_lots: 50, expiry: '2026-12-31' },
];
const html = (p: Partial<Parameters<typeof LotsCard>[0]>) =>
    renderToStaticMarkup(<LotsCard settings={settings} saved={{}} realOn={false} disabled={false} onSave={async () => {}} {...p} />);

describe('lots per trade', () => {
    it('shows one lot and its quantity until another number is saved', () => {
        expect(html({})).toContain('1 × 65 = 65 quantity');
        expect(html({ saved: { SENSEX: 2 } })).toContain('2 × 20 = 40 quantity (31 Dec expiry), max 50 lots');
    });
    it('says when the lot size or the engine is missing', () => {
        expect(html({ settings: [{ index: 'NIFTY', lots: 1 }] })).toContain('Lot size unknown');
        expect(html({ settings: undefined })).toContain('Waiting for the strategy engine');
    });
    it('takes whole lots up to the exchange limit', () => {
        const now = { NIFTY: 1, SENSEX: 1 };
        expect(readLots(settings, { NIFTY: '27' }, now)).toEqual({ lots: { NIFTY: 27, SENSEX: 1 }, error: '' });
        for (const bad of ['28', '0', '-1', '1.5', 'x']) {
            const r = readLots(settings, { NIFTY: bad }, now);
            expect(r.error).toContain('from 1 to 27');
            expect(r.lots).toEqual(now);
        }
    });
    it('finds raised lots, which need a yes with real orders on', () => {
        expect(raisedLots({ NIFTY: 2, SENSEX: 1 }, { NIFTY: 1, SENSEX: 3 })).toEqual(['SENSEX 1 → 3']);
        expect(raisedLots({}, { NIFTY: 1 })).toEqual([]);
    });
});
