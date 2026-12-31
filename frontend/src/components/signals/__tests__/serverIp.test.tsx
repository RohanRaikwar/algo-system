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
    it('offers a test that sends no order', () => {
        const h = html({ ip: '198.51.100.9' });
        expect(h).toContain('Test with Angel');
        expect(h).toContain('Sends no order');
    });
    const tested = (result: 'accepted' | 'refused' | 'unclear', message: string, ip = '198.51.100.9') =>
        html({ ip: '198.51.100.9', test: { result, message, ip, at: '2026-12-31T09:00:00Z' } });
    it('shows the three results', () => {
        expect(tested('accepted', 'Order not found')).toContain('Accepted');
        expect(tested('refused', 'Invalid IP')).toContain('Refused');
        const h = tested('unclear', 'Something went wrong');
        expect(h).toContain('Not clear');
        expect(h).toContain('Something went wrong');
    });
    it('shows how long Angel took, when it answered', () => {
        const test = { result: 'accepted' as const, message: 'Order not found', ip: '198.51.100.9', at: '2026-12-31T09:00:00Z' };
        expect(html({ ip: '198.51.100.9', test: { ...test, ms: 84.6 } })).toContain('Angel answered in 85 ms');
        expect(html({ ip: '198.51.100.9', test })).not.toContain('answered in');
    });
    it('marks a result for an earlier IP as out of date', () => {
        const h = tested('accepted', 'Order not found', '203.0.113.7');
        expect(h).toContain('Out of date');
        expect(h).not.toContain('Accepted');
    });
});
