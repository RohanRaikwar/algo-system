import { describe, it, expect, beforeEach, vi } from 'vitest';
import { useAuthStore } from '../useAuthStore';

// Mock the API layer so no network happens.
vi.mock('../../services/api', () => ({
    authRequired: vi.fn(),
    login: vi.fn(),
    logoutSession: vi.fn(),
}));

import { authRequired, login as apiLogin } from '../../services/api';

beforeEach(() => {
    try { localStorage.clear(); } catch { /* node */ }
    useAuthStore.setState({ status: 'checking', token: '', error: '' });
    vi.clearAllMocks();
});

describe('useAuthStore', () => {
    it('init: auth off -> authed without a token', async () => {
        (authRequired as unknown as ReturnType<typeof vi.fn>).mockResolvedValue(false);
        await useAuthStore.getState().init();
        expect(useAuthStore.getState().status).toBe('authed');
    });

    it('init: auth on, no token -> locked', async () => {
        (authRequired as unknown as ReturnType<typeof vi.fn>).mockResolvedValue(true);
        await useAuthStore.getState().init();
        expect(useAuthStore.getState().status).toBe('locked');
    });

    it('login stores the token and authes', async () => {
        (apiLogin as unknown as ReturnType<typeof vi.fn>).mockResolvedValue('tok-xyz');
        await useAuthStore.getState().login('123456');
        expect(useAuthStore.getState().status).toBe('authed');
        expect(useAuthStore.getState().token).toBe('tok-xyz');
    });

    it('login failure sets an error and stays locked', async () => {
        (apiLogin as unknown as ReturnType<typeof vi.fn>).mockRejectedValue(new Error('wrong password'));
        await expect(useAuthStore.getState().login('000000')).rejects.toThrow();
        expect(useAuthStore.getState().status).not.toBe('authed');
        expect(useAuthStore.getState().error).toBe('Wrong password');
    });

    it('logout clears the token', async () => {
        (apiLogin as unknown as ReturnType<typeof vi.fn>).mockResolvedValue('tok-1');
        await useAuthStore.getState().login('123456');
        useAuthStore.getState().logout();
        expect(useAuthStore.getState().status).toBe('locked');
    });
});
