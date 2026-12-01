import { describe, expect, it } from 'vitest';
import { historyRetryDelay, OptionAPIError } from './optionChain';

describe('historyRetryDelay', () => {
    it('retries an Angel rate limit, then gives up', () => {
        const busy = new OptionAPIError('Angel is busy (rate limit), try again shortly', 503, 10);
        expect(historyRetryDelay(busy, 0)).toBe(10);
        expect(historyRetryDelay(new OptionAPIError('Angel One API rate limit: Access denied because of exceeding access rate', 502), 1)).toBe(10);
        expect(historyRetryDelay(busy, 5)).toBeNull();
    });
    it('does not retry other errors', () => {
        expect(historyRetryDelay(new OptionAPIError('token "x" is not numeric', 400), 0)).toBeNull();
        expect(historyRetryDelay(new Error('network'), 0)).toBeNull();
    });
});
