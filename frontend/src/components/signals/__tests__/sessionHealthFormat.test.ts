import { describe, expect, it } from 'vitest';
import { formatGoDuration } from '../sessionHealthFormat';

describe('formatGoDuration', () => {
    it('formats a Go duration', () => {
        expect(formatGoDuration('4m46.610719579s')).toBe('4m 46s');
        expect(formatGoDuration('1h2m3s')).toBe('1h 2m 3s');
        expect(formatGoDuration('0s')).toBe('0s');
    });
    it('keeps odd input and handles empty', () => {
        expect(formatGoDuration('soon')).toBe('soon');
        expect(formatGoDuration(undefined)).toBe('N/A');
    });
});
