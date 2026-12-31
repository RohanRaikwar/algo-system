import { describe, expect, it } from 'vitest';
import { formatGoDuration, sessionIssue } from '../sessionHealthFormat';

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

describe('sessionIssue', () => {
    const base = { service: 'api_gateway', purpose: '' };
    it('is null after a good login', () => {
        expect(sessionIssue({ ...base, valid: true, last_error_kind: '' })).toBeNull();
        expect(sessionIssue(base)).toBeNull();
    });
    it('says Angel cannot be reached, since when in IST, and that the session lives', () => {
        const t = sessionIssue({ ...base, valid: true, last_error_kind: 'unreachable', last_error: 'No answer from Angel in time', failing_since: '2026-12-31T18:42:37Z' })!;
        expect(t).toContain('Cannot reach Angel since 00:12 IST');
        expect(t).toContain('not expired yet');
    });
    it('names a rate limit and a refusal', () => {
        expect(sessionIssue({ ...base, valid: false, last_error_kind: 'rate_limited' })).toContain('Angel rate limit');
        expect(sessionIssue({ ...base, valid: false, last_error_kind: 'refused', last_error: 'login failed: Invalid totp' })).toContain('Invalid totp');
    });
});
