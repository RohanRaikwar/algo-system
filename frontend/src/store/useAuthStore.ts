import { create } from 'zustand';
import { getToken, setToken, fireLogout } from '../services/authFetch';
import { authRequired, login as apiLogin, logoutSession } from '../services/api';

// Dashboard session state. `required` is learnt from the gateway: when the
// server has no PIN set, auth is off and the app renders without a login. While
// `required` is unknown (initial check in flight) the app shows a brief splash.

type AuthStatus = 'checking' | 'locked' | 'authed';

const PIN_KEY = 'tg-admin-pin'; // reused by ChannelManager for admin writes

interface AuthStore {
    status: AuthStatus;
    token: string;
    error: string;
    /** Run once at startup: learn if auth is required and whether we hold a token. */
    init: () => Promise<void>;
    login: (password: string) => Promise<void>;
    /** Accept a token minted another way (e.g. fingerprint unlock). */
    acceptToken: (token: string) => void;
    logout: () => void;
}

export const useAuthStore = create<AuthStore>((set, get) => ({
    status: 'checking',
    token: getToken(),
    error: '',

    init: async () => {
        const required = await authRequired();
        if (!required) {
            set({ status: 'authed' });
            return;
        }
        // Auth on: a stored token lets the app try to render; a 401 on the first
        // real request fires "auth:logout" and drops back here.
        set({ status: getToken() ? 'authed' : 'locked' });
    },

    login: async (password: string) => {
        set({ error: '' });
        try {
            const token = await apiLogin(password);
            setToken(token);
            // Password == TG_ADMIN_PIN: pre-fill the admin PIN for channel saves.
            try { sessionStorage.setItem(PIN_KEY, password); } catch { /* private mode */ }
            set({ token, status: 'authed' });
        } catch (e) {
            set({ error: e instanceof Error && e.message === 'wrong password' ? 'Wrong password' : 'Login failed' });
            throw e;
        }
    },

    acceptToken: (token: string) => {
        setToken(token);
        set({ token, status: 'authed', error: '' });
    },

    logout: () => {
        logoutSession();
        setToken('');
        try { sessionStorage.removeItem(PIN_KEY); } catch { /* ignore */ }
        set({ token: '', status: 'locked' });
    },
}));

// A forced logout from authFetch (expired/invalid token) returns to login.
if (typeof window !== 'undefined') {
    window.addEventListener('auth:logout', () => {
        const s = useAuthStore.getState();
        if (s.status === 'authed') useAuthStore.setState({ status: 'locked', token: '' });
    });
}

// re-export so callers don't need two imports
export { fireLogout };
