// Session token plumbing. The token is minted by POST /api/auth/login and kept
// in localStorage so it survives reloads. authFetch attaches it as a Bearer
// header and, on a 401, clears it and fires "auth:logout" so the app returns to
// the login screen. Kept free of store imports to avoid an import cycle.

const TOKEN_KEY = 'dash-session';

export function getToken(): string {
    try {
        return localStorage.getItem(TOKEN_KEY) ?? '';
    } catch {
        return '';
    }
}

export function setToken(tok: string) {
    try {
        if (tok) localStorage.setItem(TOKEN_KEY, tok);
        else localStorage.removeItem(TOKEN_KEY);
    } catch {
        /* private mode: token lives only in memory for this tab via the store */
    }
}

/** Broadcast a forced logout (bad/expired token) so the auth store can react. */
export function fireLogout() {
    try {
        window.dispatchEvent(new Event('auth:logout'));
    } catch {
        /* non-DOM env (tests) */
    }
}

/** fetch wrapper that adds the session Bearer and clears it on 401. */
export async function authFetch(input: RequestInfo | URL, init: RequestInit = {}): Promise<Response> {
    const headers = new Headers(init.headers || {});
    const tok = getToken();
    if (tok && !headers.has('Authorization')) headers.set('Authorization', `Bearer ${tok}`);
    const res = await fetch(input, { ...init, headers });
    if (res.status === 401) {
        setToken('');
        fireLogout();
    }
    return res;
}
