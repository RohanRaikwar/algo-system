import { describe, expect, it, vi } from 'vitest';
import type { LLMCompany, LLMReading } from '../../services/api';
import { ModelLists, applyPick, differing, limitsText, listKey, matchModels, messagesFor, readingText, trialText } from './llmModels';

const co = (id: string, more: Partial<LLMCompany> = {}): LLMCompany => ({ id, name: id, url: 'https://x.ai/v1', model: 'm1', has_key: true, ...more });
const call = (more: Partial<LLMReading> = {}): LLMReading => ({ english: '', kind: 'new_call', underlying: 'SENSEX', strike: 85000, option_type: 'CE', trigger: '320', sl: '290', targets: ['360', '400'], action: '', new_sl: '', ...more });
const exit = call({ kind: 'follow_up', action: 'exit', targets: [] });

describe('model lists', () => {
    it('belong to one address and key', () => {
        expect(listKey(co('a', { has_key: false }))).toBe('');
        expect(listKey(co('a', { url: 'not an address' }))).toBe('');
        expect(listKey(co('a'))).not.toBe(listKey(co('b')));
        expect(listKey(co('a', { key: 'k1' }))).not.toBe(listKey(co('a', { key: 'k2' })));
        expect(listKey(co('a', { key: 'k1' }))).not.toBe(listKey(co('a', { key: 'k1', url: 'https://y.ai/v1' })));
        expect(listKey(co('', { has_key: false, key_from: 'a' }))).toBe(listKey(co('a')));
    });
    it('are asked for once, again only after a failure', async () => {
        const lists = new ModelLists();
        const ok = vi.fn(async () => ({ models: ['a'], key_ok: true }));
        await Promise.all([lists.load('k', ok), lists.load('k', ok)]);
        expect(ok).toHaveBeenCalledTimes(1);
        await expect(lists.load('bad', async () => { throw new Error('refused'); })).rejects.toThrow('refused');
        await expect(lists.load('bad', ok)).resolves.toEqual({ models: ['a'], key_ok: true });
        lists.forget('k');
        await lists.load('k', ok);
        expect(ok).toHaveBeenCalledTimes(3);
    });
    it('are searched by words', () => {
        expect(matchModels(['qwen/qwen3-32b', 'llama-8b', 'Qwen-8b'], 'qwen 8b')).toEqual(['Qwen-8b']);
        expect(matchModels(['a', 'b'], ' ')).toEqual(['a', 'b']);
    });
});

describe('applyPick', () => {
    const list = [co('a', { rpd: 100 }), co('b')];
    it('replaces, adds or puts first, and leaves the saved list alone', () => {
        expect(applyPick(list, { mode: 'replace', companyId: 'a', model: 'm2' }, 9)).toEqual([co('a', { rpd: 100, model: 'm2', reasoning: '' }), co('b')]);
        const added = applyPick(list, { mode: 'add', companyId: 'a', model: 'm2' }, 9) as LLMCompany[];
        expect(added[2]).toEqual({ id: '', name: 'a 2', url: 'https://x.ai/v1', model: 'm2', key_from: 'a' });
        expect((applyPick(list, { mode: 'first', companyId: 'b', model: 'm1' }, 9) as LLMCompany[]).map(c => c.id)).toEqual(['b', 'a']);
        expect(list).toEqual([co('a', { rpd: 100 }), co('b')]);
    });
    it('says why it cannot', () => {
        expect(applyPick(list, { mode: 'add', companyId: 'a', model: 'm2' }, 2)).toMatch(/At most 2/);
        expect(applyPick(list, { mode: 'add', companyId: 'gone', model: 'm2' }, 9)).toMatch(/removed/);
    });
});

describe('results', () => {
    it('counts messages by the smaller limit', () => {
        expect(messagesFor(100, 50_000, 1000)).toBe(50);
        expect(messagesFor(100, undefined, 1000)).toBe(100);
        expect(messagesFor(undefined, 8000, 1240)).toBe(6);
        expect(messagesFor(undefined, 500, 1000)).toBe(0);
        expect(messagesFor(100, 8000, 0)).toBe(100);
        expect(messagesFor(undefined, undefined, 1000)).toBeUndefined();
        expect(limitsText({ rpd: 100, tpm: 8000 }, 1240)).toBe('100 a day, 6 a minute');
        expect(limitsText({}, 1240)).toBe('');
    });
    it('says what was read', () => {
        expect(readingText(call())).toBe('New call: SENSEX 85000 CE, entry 320, SL 290, targets 360, 400');
        expect(readingText(exit)).toBe('Follow-up: exit');
        expect(readingText(call({ kind: 'noise' }))).toBe('Not about a trade');
        expect(trialText({ ok: true, ms: 600, tokens: 1240, tokens_in: 1180, tokens_out: 60, reading: exit }, { rpd: 100 }))
            .toBe('0.6 s · 1,240 tokens (1,180 in, 60 out) · Follow-up: exit · your limits: about 100 a day');
        expect(trialText({ ok: true, ms: 2100 }, {})).toMatch(/slow.*tokens not reported/);
    });
    it('marks answers that would trade differently', () => {
        const same = call({ trigger: 'above 320.00', underlying: 'sensex', english: 'other words' });
        expect(differing([call(), same, call({ sl: '280' })])).toEqual([false, false, true]);
        expect(differing([call(), exit])).toEqual([true, true]);
        expect(differing([call(), undefined])).toEqual([false, false]);
        expect(differing([call(), same])).toEqual([false, false]);
    });
});
