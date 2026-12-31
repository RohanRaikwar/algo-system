import { describe as group, expect, it } from 'vitest';
import { armedLevels, contract, describe, duration, hint, rupees, stepName } from './humanize';

group('helpers', () => {
    it('formats money, contracts and durations', () => {
        expect(rupees(10500)).toBe('₹105.00');
        expect(rupees(123456)).toBe('₹1,234.56');
        expect(contract('NIFTY01DEC2625800PE')).toBe('NIFTY 25800 PE (1 Dec)');
        expect(contract('SENSEX26N0564600CE')).toBe('SENSEX26N0564600CE');
        // Monthly BSE symbols: year, month, strike (no day).
        expect(contract('SENSEX26DEC81800PE')).toBe('SENSEX 81800 PE (Dec 2026)');
        expect(contract('BANKNIFTY26JAN2757000CE')).toBe('BANKNIFTY 57000 CE (26 Jan)');
        expect(duration('1h30m0s')).toBe('1 h 30 min');
        expect(duration('90m')).toBe('90 min');
        expect(stepName('FIRST_TICK')).toBe('First price');
        expect(stepName('SOMETHING_NEW')).toBe('something new');
        expect(hint('FIRST_TICK')).toContain('snapshot');
        expect(hint('ARMED')).toBe('');
    });
});

group('describe', () => {
    it('reads the events of the screenshot call', () => {
        expect(describe('ARMED', 'NIFTY01DEC2625800PE above 10500 SL 10300 (REGEX_FIRST), waits 90m')).toBe(
            'Watching NIFTY 25800 PE (1 Dec). Buy when the price goes above ₹105.00; stop loss ₹103.00. Waits up to 90 min. Read by: fast pattern read, LLM checks after.');
        expect(describe('FIRST_TICK', 'premium=10635 feed lag 1088ms')).toBe('First live price after the call: ₹106.35. First price age 1.09 s.');
        expect(describe('FIRST_TICK', 'premium=9445')).toBe('First live price after the call: ₹94.45.');
        expect(describe('DROPPED', 'premium 10285 hit stop 10300 before entry 10500')).toBe(
            'Not bought: the price fell to ₹102.85, below the stop loss ₹103.00, before it reached the entry ₹105.00.');
        expect(describe('DROPPED', 'expired: no entry 10500 within 1h30m0s')).toBe('Not bought: the price did not reach the entry ₹105.00 within 1 h 30 min.');
    });

    it('reads entries and exits', () => {
        expect(describe('ENTERED', 'NIFTY01DEC2625800PE premium=10520 sl=10300 target=13200 targets=[12000 13200] lots=3')).toBe(
            'Buy 3 lots of NIFTY 25800 PE (1 Dec) at ₹105.20. Stop loss ₹103.00, targets ₹120.00, ₹132.00.');
        expect(describe('FILLED', 'paper NIFTY01DEC2625800PE fill=10530 qty=225 (signal premium 10520)')).toBe(
            'Paper order filled: 225 qty of NIFTY 25800 PE (1 Dec) at ₹105.30 (signal price ₹105.20).');
        expect(describe('PARTIAL_EXIT', 'TG T1 premium=12010 t1=12000 entry=10520: sell 2 of 3 lots, rest to 13200')).toBe(
            'First target ₹120.00 reached (price ₹120.10, bought at ₹105.20). Selling 2 of 3 lots; the rest aims for ₹132.00.');
        expect(describe('EXIT', 'TG SL premium=10290 sl=10300 entry=10520')).toBe(
            'Stop loss hit: the price fell to ₹102.90, at or below the stop ₹103.00 (bought at ₹105.20).');
        expect(describe('EXIT', 'TG TARGET premium=13210 target=13200 entry=10520')).toBe(
            'Sold at target: the price ₹132.10 reached the target ₹132.00 (bought at ₹105.20).');
        expect(describe('SL_RAISED', 'T1 hit → stop 10520 (was 10300)')).toBe('Stop loss moved from ₹103.00 to ₹105.20 (T1 hit).');
    });

    it('reads the advice to book a small profit', () => {
        expect(describe('EXIT', 'TG CALLER book small profit premium=8800 entry=7265 msg=1:9')).toBe(
            'The caller advised to book a small profit: sold at about ₹88.00 (bought at ₹72.65).');
        expect(describe('BOOK_SKIPPED', 'premium 7000 not above entry 7265, stop 4000 kept, caller 1:9')).toBe(
            'The caller advised to book a small profit, but the price ₹70.00 is not above our buy price ₹72.65. Trade kept, stop loss ₹40.00.');
        expect(describe('BOOK_SKIPPED', 'not bought yet, caller 1:9')).toBe(
            'The caller advised to book a small profit, but this call is not bought yet. It keeps waiting.');
        expect(describe('BOOK_SKIPPED', 'entry order not filled yet, caller 1:9')).toBe(
            'The caller advised to book a small profit, but our buy order is not filled yet. It keeps waiting.');
        expect(stepName('BOOK_SKIPPED')).toBe('No profit to book');
    });

    it('reads a call that waits for its hidden levels', () => {
        expect(describe('LEVELS_MISSING', "waiting for the caller's stop loss and target")).toBe(
            "This call does not give a stop loss and target. This channel needs them, so we wait for the caller to post them.");
        expect(describe('LEVELS_MISSING', "caller 1:9 says Active: waiting for the caller's target")).toBe(
            "The caller confirmed the call, but it still has no target. We buy as soon as the caller posts it.");
        expect(describe('LEVELS_READY', 'stop 19000 targets [24000 26000]')).toBe(
            'The caller gave the missing levels: stop loss ₹190.00, targets ₹240.00, ₹260.00.');
        expect(describe('DROPPED', 'expired: no stop loss from the caller within 1h30m0s (entry 22000)')).toBe(
            'Not bought: the caller did not give a stop loss within 1 h 30 min (entry ₹220.00).');
        expect(stepName('LEVELS_MISSING')).toBe('Waiting for levels');
        expect(stepName('LEVELS_READY')).toBe('Levels given');
    });

    it('keeps unknown text as it is', () => {
        expect(describe('REFUSED', 'daily loss limit reached')).toBe('daily loss limit reached');
        expect(describe('ARMED', 'something else')).toBe('something else');
    });
});

group('wait for Active', () => {
    it('reads a range call (entry low to range top)', () => {
        expect(describe('ARMED', 'NIFTY08DEC2625900PE above 17500 to 18000 SL 16000 (AGREE), waits 90m for Active')).toBe(
            'Waiting for the caller to confirm (Active) on NIFTY 25900 PE (8 Dec): entry ₹175.00–₹180.00, stop loss ₹160.00. Waits up to 90 min, then drops. Read by: ' + describe('ARMED', 'X above 1 SL 1 (AGREE), waits 1m for Active').split('Read by: ')[1]);
        expect(armedLevels('X above 17500 to 18000 SL 16000 (AGREE), waits 90m')).toEqual({ entry: 17500, entryHigh: 18000, stop: 16000 });
        expect(armedLevels('X above 17500 SL 16000 (AGREE), waits 90m')).toEqual({ entry: 17500, stop: 16000 });
    });

    it('reads the waiting call, the stop touch, Active and the expiry', () => {
        expect(describe('ARMED', 'NIFTY01DEC2625800PE above 10500 SL 10300 (REGEX_FIRST), waits 90m for Active')).toBe(
            'Waiting for the caller to confirm (Active) on NIFTY 25800 PE (1 Dec): entry ₹105.00, stop loss ₹103.00. Waits up to 90 min, then drops. Read by: fast pattern read, LLM checks after.');
        expect(describe('LATE_FILL', 'fill 17900 is 700 above entry 17200: stop 15700→16400, T1 18000→18700')).toBe(
            "Bought ₹7.00 above the caller's entry ₹172.00: stop loss moved ₹157.00 → ₹164.00, first target ₹180.00 → ₹187.00.");
        expect(describe('LATE_FILL', 'fill 16386 is 386 above entry 16000: stop 14500 unchanged, targets unchanged [17500]')).toBe(
            "Bought ₹3.86 above the caller's entry ₹160.00: stop loss stays ₹145.00, targets unchanged.");
        expect(describe('LATE_FILL', 'fill 16386 is 386 above entry 16000: stop 14500→14886, targets unchanged [17500]')).toBe(
            "Bought ₹3.86 above the caller's entry ₹160.00: stop loss moved ₹145.00 → ₹148.86, targets unchanged.");
        expect(stepName('LATE_FILL')).toBe('Late fill');
        expect(stepName('ENTRY_MODIFIED')).toBe('Entry modified');
        expect(describe('ENTRY_MODIFIED', 'caller 42:5765: entry 23500→21500, stop 22500→20500, default targets [24500 27000 30000]→[22500 25000 28000]')).toBe(
            'The caller moved the entry ₹235.00 → ₹215.00: stop loss ₹225.00 → ₹205.00, default targets ₹245.00, ₹270.00, ₹300.00 → ₹225.00, ₹250.00, ₹280.00.');
        expect(describe('TARGETS_SET', 'targets [22500 25000 28000] (were [24500 27000 30000])')).toBe(
            'Targets set to ₹225.00, ₹250.00, ₹280.00 (were ₹245.00, ₹270.00, ₹300.00).');
        expect(describe('TARGETS_SET', 'targets from LLM [26000 29000] (were [26000])')).toBe(
            "The pattern read missed the caller's targets; the LLM read ₹260.00, ₹290.00 (was ₹260.00).");
        expect(describe('REBASED', 'Active at premium 22670, at or below stop 24000: stop 24000→21670, default targets [26000]→[23670] (same distance from entry 25000)')).toBe(
            "Caller confirmed with the price ₹226.70 below the stop loss ₹240.00: buying anyway, stop loss moved to ₹216.70, default target ₹260.00 → ₹236.70 (same distance as the call's entry ₹250.00).");
        expect(describe('REBASED', 'filled at 22700: stop 21700, targets [23700]')).toBe('Filled at ₹227.00: stop loss ₹217.00, targets ₹237.00.');
        expect(describe('AT_STOP_WAITING', 'premium 10285 at stop 10300, still waiting for Active')).toBe(
            'Price ₹102.85 touched the stop loss ₹103.00. Still waiting for the caller; not cancelled.');
        expect(describe('AT_STOP_WAITING', 'premium 27935 at stop 28000, still waiting for entry 31000')).toBe(
            'Price ₹279.35 touched the stop loss ₹280.00. Still waiting for the entry ₹310.00; not cancelled.');
        expect(describe('ACTIVE', 'caller 1:50 premium=11800 limit=11000')).toContain('already above the buy limit ₹110.00');
        expect(describe('ACTIVE', 'caller 1:50 premium=10600 limit=11000')).toBe('Caller confirmed. Live price ₹106.00. Buy order up to ₹110.00 (entry + cap).');
        expect(describe('DROPPED', 'expired: no Active from the caller within 1h30m0s (entry 10500)')).toBe(
            'Dropped: the caller did not confirm (Active) within 1 h 30 min. Entry was ₹105.00.');
        expect(stepName('AT_STOP_WAITING')).toBe('Price at stop');
        expect(describe('NO_PRICE_CHECK', 'no price of NIFTY06OCT2624500CE within 2s of Active')).toBe(
            "No live price of NIFTY06OCT2624500CE within 2 s of the caller's Active: buying at the limit without checking the price.");
    });

    it('replaced and re-armed calls', () => {
        expect(describe('SUPERSEDED', 'replaced by call 42:9 on the same contract NIFTY06OCT2624500CE')).toContain('only if the caller replies');
        expect(describe('ARMED', "stopped out before the caller's Active: waits for the caller's Active until 11:30")).toBe(
            'Sold. Bought again only if the caller posts "Active" or a price before 11:30.');
    });

    it('past candles and unfilled orders', () => {
        expect(describe('CONFIRMED_IN_TRADE', 'caller 1:9')).toBe('Caller confirmed, already in the trade. Nothing more is bought.');
        expect(describe('PAST_FALLING', 'last 10 candles: falling from 15200, now 14400 (checked in 120 ms)')).toBe(
            'Warning: the last 10 one-minute candles are falling, from ₹152.00 to ₹144.00. The trade is not blocked. Checked in 120 ms.');
        expect(describe('PAST_CHECK', 'last 10 candles: rising from 14220, now 14665 (checked in 0 ms)')).toBe('Last 10 one-minute candles: going up from ₹142.20 to ₹146.65. Checked in 0 ms.');
        expect(describe('ENTRY_REFUSED', 'not filled: TG TARGET premium=15045 target=15000 sell=15000 entry=14000')).toBe(
            'Order not filled: the price ₹150.45 reached the target ₹150.00 before the buy order filled. Order withdrawn, nothing was bought.');
    });
});
