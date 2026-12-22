import { afterEach, describe, expect, it, vi } from 'vitest';
import { setToken, shareTokenWithWorker } from './authFetch';

const swSource = Object.values(import.meta.glob('../../public/sw.js', { query: '?raw', import: 'default', eager: true }))[0] as string;

/** An in-memory CacheStorage, shared by the page and the worker. */
function fakeCaches() {
    const stores = new Map<string, Map<string, string>>();
    return {
        open: async (name: string) => {
            const m = stores.get(name) ?? new Map<string, string>();
            stores.set(name, m);
            return {
                put: async (k: string, r: Response) => { m.set(k, await r.text()); },
                match: async (k: string) => (m.has(k) ? new Response(m.get(k)) : undefined),
                delete: async (k: string) => m.delete(k),
            };
        },
    };
}

/** Runs public/sw.js and fires pushsubscriptionchange; returns its fetch calls. */
async function renewSubscription(caches: unknown) {
    const on: Record<string, (e: unknown) => void> = {};
    const fetchMock = vi.fn(async (..._args: [string, RequestInit?]) => new Response(JSON.stringify({ key: 'aGk' })));
    const self = {
        addEventListener: (n: string, f: (e: unknown) => void) => { on[n] = f; },
        location: { href: 'https://x/sw.js?api=https%3A%2F%2Fgw', origin: 'https://x' },
        registration: { pushManager: { subscribe: async () => ({ endpoint: 'e' }) } },
    };
    new Function('self', 'fetch', 'caches', swSource)(self, fetchMock, caches);
    let done: Promise<unknown> = Promise.resolve();
    on.pushsubscriptionchange({ waitUntil: (p: Promise<unknown>) => { done = p; } });
    await done;
    return fetchMock.mock.calls.map(([url, init]) => [url, new Headers(init?.headers).get('Authorization')]);
}

describe('service worker login', () => {
    afterEach(() => vi.unstubAllGlobals());

    it('renews the alert subscription with the session token', async () => {
        const caches = fakeCaches();
        vi.stubGlobal('caches', caches);
        await setToken('tok');
        expect(await renewSubscription(caches)).toEqual([
            ['https://gw/api/push/vapid-public-key', 'Bearer tok'],
            ['https://gw/api/push/subscribe', 'Bearer tok'],
        ]);
        await setToken(''); // logout
        expect((await renewSubscription(caches))[0][1]).toBeNull();
    });

    it('shares the token of a session from before this version', async () => {
        const caches = fakeCaches();
        vi.stubGlobal('caches', caches);
        vi.stubGlobal('localStorage', { getItem: () => 'old', setItem: () => {}, removeItem: () => {} });
        await shareTokenWithWorker();
        expect((await renewSubscription(caches))[0][1]).toBe('Bearer old');
    });

    it('works without cache storage', async () => {
        vi.stubGlobal('caches', undefined);
        await expect(setToken('tok')).resolves.toBeUndefined();
    });
});
