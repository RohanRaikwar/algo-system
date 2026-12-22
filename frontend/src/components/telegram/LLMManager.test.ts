import { describe, expect, it } from 'vitest';
import { PRESETS, limitOf, sharedAddress } from './LLMManager';
import { freeName } from './llmModels';

describe('limitOf', () => {
    it('reads a limit, blank = not set, null = no number above 0', () => {
        expect(limitOf('')).toBeUndefined();
        expect(limitOf(' 1,000 ')).toBe(1000);
        expect(limitOf('8000')).toBe(8000);
        expect(limitOf('0')).toBeNull();
        expect(limitOf('-1')).toBeNull();
        expect(limitOf('1.5')).toBeNull();
        expect(limitOf('100k')).toBeNull();
    });
});

describe('freeName', () => {
    it('never repeats a name', () => {
        expect(freeName('Gemini', [])).toBe('Gemini');
        expect(freeName('Gemini', ['gemini'])).toBe('Gemini 2');
        expect(freeName('Gemini', ['Gemini', 'Gemini 2 '])).toBe('Gemini 3');
    });
});

describe('sharedAddress', () => {
    const c = (name: string, url: string, more = {}) => ({ id: name, name, url, ...more });
    it('names different keys on one host', () => {
        expect(sharedAddress([c('a', 'https://x.ai/v1', { key: 'k1' }), c('b', 'https://y.ai/v1', { key: 'k2' }), c('new', '')])).toEqual([]);
        expect(sharedAddress([c('a', 'https://x.ai/v1', { key_last4: '1111' }), c('b', 'https://X.ai/v2', { key: 'k2' }), c('c', 'https://y.ai')])).toEqual(['a', 'b']);
    });
    it('is quiet about models of one key', () => {
        expect(sharedAddress([c('a', 'https://x.ai/v1', { key_last4: '1111' }), c('b', 'https://x.ai/v1', { key_last4: '1111' }), c('n', 'https://x.ai/v1', { key_from: 'a' })])).toEqual([]);
    });
    it('presets are https and differ', () => {
        const urls = PRESETS.filter(p => p.url).map(p => p.url);
        expect(urls.every(u => u.startsWith('https://'))).toBe(true);
        expect(new Set(urls).size).toBe(urls.length);
        expect(urls).toContain('https://api.groq.com/openai/v1');
    });
});
