import { describe, expect, it } from 'vitest';
import { strategyNameFor } from './ChannelManager';

describe('strategyNameFor', () => {
    it('matches the backend default (model.TGStrategyNameFor)', () => {
        expect(strategyNameFor('TRADER HIMANSHU', 42)).toBe('TG_TRADER_HIMANSHU');
        expect(strategyNameFor('Stock ideas by TCI 🚀', 42)).toBe('TG_STOCK_IDEAS_BY_TCI');
        expect(strategyNameFor('  --- ', 42)).toBe('TG_42');
        expect(strategyNameFor('Indian-Operator (Live)!', 42)).toBe('TG_INDIAN_OPERATOR_LIVE');
    });
});
