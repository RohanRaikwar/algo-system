import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fetchChain, fetchChainIndexes, fetchOptionCandles, watchOption } from './optionChain';
import { startMarketStatusPoll, useMarketStatusStore } from '../store/useMarketStatusStore';

const reply = (status: number, body: unknown) => new Response(JSON.stringify(body), { status });

describe('calls behind the login', () => {
    const fetchMock = vi.fn();
    beforeEach(() => {
        vi.stubGlobal('localStorage', { getItem: () => 'tok', setItem: () => {}, removeItem: () => {} });
        vi.stubGlobal('fetch', fetchMock);
        fetchMock.mockReset();
        fetchMock.mockImplementation(async () => reply(200, {}));
        useMarketStatusStore.setState({ status: null });
    });
    afterEach(() => vi.unstubAllGlobals());

    const auth = (i: number) => new Headers(fetchMock.mock.calls[i][1]?.headers).get('Authorization');

    it('the option chain sends the session token', async () => {
        await fetchChainIndexes();
        await fetchChain('NIFTY');
        await fetchOptionCandles('NFO', '1', 60);
        await watchOption('NFO', '1');
        expect([0, 1, 2, 3].map(auth)).toEqual(Array(4).fill('Bearer tok'));
        expect(new Headers(fetchMock.mock.calls[3][1].headers).get('Content-Type')).toBe('application/json');
    });

    it('market status sends the token, and an error reply is not a status', async () => {
        fetchMock.mockImplementation(async () => reply(401, { error: 'unauthorized' }));
        startMarketStatusPoll()();
        await vi.waitFor(() => expect(fetchMock).toHaveBeenCalled());
        await new Promise(r => setTimeout(r, 5));
        expect(auth(0)).toBe('Bearer tok');
        expect(useMarketStatusStore.getState().status).toBeNull();
    });
});

// Every gateway path but /api/auth needs the token: a plain fetch gets 401.
describe('plain fetch', () => {
    it('is used only for the login itself', () => {
        const files = import.meta.glob('../**/*.{ts,tsx}', { query: '?raw', import: 'default', eager: true }) as Record<string, string>;
        const bad = Object.entries(files)
            .filter(([f]) => !/\.test\.tsx?$/.test(f) && !f.endsWith('authFetch.ts'))
            .flatMap(([f, src]) => src.split('\n').filter(l => /(?<![\w.])fetch\(/.test(l) && !l.includes('/api/auth/')).map(l => `${f}: ${l.trim()}`));
        expect(Object.keys(files).length).toBeGreaterThan(50);
        expect(bad).toEqual([]);
    });
});
