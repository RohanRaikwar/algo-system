import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { ServerIp } from '../ServerIp';

const html = (ip: Parameters<typeof ServerIp>[0]['ip']) => renderToStaticMarkup(<ServerIp ip={ip} />);

describe('server IP for Angel', () => {
    it('shows the IP to add at Angel when none is registered here', () => {
        const h = html({ ip: '198.51.100.9' });
        expect(h).toContain('198.51.100.9');
        expect(h).toContain('>Copy<');
        expect(h).toContain('Add this IP to your Angel SmartAPI app');
    });
    it('says when it matches the registered IP', () => {
        expect(html({ ip: '198.51.100.9', registered: '198.51.100.9' })).toContain('Matches');
    });
    it('warns when it does not match', () => {
        const h = html({ ip: '198.51.100.9', registered: '203.0.113.7' });
        expect(h).toContain('Does not match');
        expect(h).toContain('203.0.113.7');
    });
    it('names the earlier IP after a change', () => {
        expect(html({ ip: '198.51.100.9', previous: '203.0.113.7', changed_at: '2026-12-31T09:00:00Z' })).toContain('before: 203.0.113.7');
    });
    it('says when the IP is not known', () => {
        expect(html(undefined)).toContain('not known yet');
        expect(html({ ip: '', error: 'timeout' })).toContain('timeout');
    });
});
