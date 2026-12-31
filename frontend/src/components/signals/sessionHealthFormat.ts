import type { SessionHealth } from '../../services/api';

/** "4m46.610719579s" (a Go duration string) -> "4m 46s". Unparseable input is returned as is. */
export function formatGoDuration(d?: string): string {
    if (!d) return 'N/A';
    const m = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+(?:\.\d+)?)s)?$/.exec(d);
    if (!m || (!m[1] && !m[2] && !m[3])) return d;
    const h = Number(m[1] ?? 0), min = Number(m[2] ?? 0), sec = Math.floor(Number(m[3] ?? 0));
    const parts: string[] = [];
    if (h) parts.push(`${h}h`);
    if (h || min) parts.push(`${min}m`);
    parts.push(`${sec}s`);
    return parts.join(' ');
}

const ERROR_TITLE: Record<string, string> = {
    unreachable: 'Cannot reach Angel',
    rate_limited: 'Angel rate limit',
    refused: 'Angel refused the login',
};

/** Why the session's logins fail and what that means for it, or null when the last one worked. */
export function sessionIssue(s: SessionHealth): string | null {
    if (!s.last_error_kind) return null;
    const title = ERROR_TITLE[s.last_error_kind] ?? 'Login failed';
    const at = s.failing_since ? new Date(s.failing_since) : null;
    const since = at && !Number.isNaN(at.getTime())
        ? ` since ${at.toLocaleTimeString('en-IN', { hour: '2-digit', minute: '2-digit', hour12: false, timeZone: 'Asia/Kolkata' })} IST`
        : '';
    const detail = s.last_error ? `: ${s.last_error}.` : '.';
    if (s.last_error_kind === 'refused') return `${title}${since}${detail}`;
    return `${title}${since}${detail} ${s.valid ? 'The current session has not expired yet.' : 'The session is no longer valid.'}`;
}
