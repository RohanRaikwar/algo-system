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
