import { describe, expect, it } from 'vitest';
import { capInputOf, capPaiseOf, strategyNameFor } from './ChannelManager';

describe('strategyNameFor', () => {
    it('matches the backend default (model.TGStrategyNameFor)', () => {
        expect(strategyNameFor('TRADER HIMANSHU', 42)).toBe('TG_TRADER_HIMANSHU');
        expect(strategyNameFor('Stock ideas by TCI 🚀', 42)).toBe('TG_STOCK_IDEAS_BY_TCI');
        expect(strategyNameFor('  --- ', 42)).toBe('TG_42');
        expect(strategyNameFor('Indian-Operator (Live)!', 42)).toBe('TG_INDIAN_OPERATOR_LIVE');
    });
});

describe('entry cap input', () => {
    it('reads rupees to paise, blank = index default, rejects junk and > ₹50', () => {
        expect(capPaiseOf('')).toBe(0);
        expect(capPaiseOf('10')).toBe(1000);
        expect(capPaiseOf(' 7.5 ')).toBe(750);
        expect(capPaiseOf('50')).toBe(5000);
        expect(capPaiseOf('50.01')).toBeNull();
        expect(capPaiseOf('-1')).toBeNull();
        expect(capPaiseOf('abc')).toBeNull();
        expect(capInputOf(undefined)).toBe('');
        expect(capInputOf(1000)).toBe('10');
        expect(capInputOf(750)).toBe('7.50');
    });
});
