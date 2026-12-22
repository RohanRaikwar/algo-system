import { describe, expect, it } from 'vitest';
import { PRESETS, limitOf } from './LLMManager';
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

describe('presets', () => {
    it('are https and differ', () => {
        const urls = PRESETS.filter(p => p.url).map(p => p.url);
        expect(urls.every(u => u.startsWith('https://'))).toBe(true);
        expect(new Set(urls).size).toBe(urls.length);
        expect(urls).toContain('https://api.groq.com/openai/v1');
    });
});
