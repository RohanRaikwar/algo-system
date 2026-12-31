import { useEffect, useState } from 'react';
import { AlertTriangle, CheckCircle } from 'lucide-react';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { postIPCheck } from '../../services/api';
import type { ServerIPSnapshot, ServerIPTest } from '../../types/ws';

/** How long the server may take to report a test: Angel's answer plus the state push. */
const testWaitMs = 20_000;

function TestResult({ test, ip }: { test: ServerIPTest; ip: string }) {
    const at = new Date(test.at).toLocaleString('en-IN', { timeZone: 'Asia/Kolkata' });
    if (test.ip !== ip) {
        return <p className="mt-[8px] text-[0.8rem] text-sg-muted">Out of date: the last test was for {test.ip || 'an unknown IP'}. Test again.</p>;
    }
    return (
        <Alert variant="soft" tone={test.result === 'refused' ? 'loss' : 'muted'} className="mt-[10px]" role="status">
            {test.result === 'accepted'
                ? <><CheckCircle size={16} /> Accepted: Angel took an order request from this IP.</>
                : test.result === 'refused'
                    ? <><AlertTriangle size={16} /> Refused: register {ip} in the Angel SmartAPI app.</>
                    : <><AlertTriangle size={16} /> Not clear: this answer does not show whether the IP is accepted.</>}
            {' '}Answer: “{test.message}” ({at})
            {!!test.ms && <> Angel answered in {test.ms.toFixed(0)} ms, on the same route as real orders. One try: press again to compare.</>}
        </Alert>
    );
}

/**
 * The address this server's orders leave from, to register in the Angel
 * SmartAPI app: Angel takes API orders only from the registered static IP.
 */
export function ServerIp({ ip }: { ip?: ServerIPSnapshot }) {
    const [copied, setCopied] = useState('');

    // The test's time when the button was pressed: a newer one is the answer.
    const [waitingSince, setWaitingSince] = useState<string | null>(null);
    const [testError, setTestError] = useState('');
    const testAt = ip?.test?.at ?? '';
    const testing = waitingSince !== null && waitingSince === testAt;
    useEffect(() => {
        if (!testing) return;
        const t = setTimeout(() => {
            setWaitingSince(null);
            setTestError('No answer from the server');
        }, testWaitMs);
        return () => clearTimeout(t);
    }, [testing]);

    const runTest = async () => {
        setTestError('');
        setWaitingSince(testAt);
        try {
            await postIPCheck();
        } catch (e) {
            setWaitingSince(null);
            setTestError(e instanceof Error ? e.message : 'The test could not start');
        }
    };

    const copy = async () => {
        if (!ip?.ip) return;
        try {
            await navigator.clipboard.writeText(ip.ip);
            setCopied('Copied');
        } catch {
            setCopied('Select the IP and copy it by hand');
        }
    };

    const differs = !!ip?.ip && !!ip.registered && ip.ip !== ip.registered;
    return (
        <div className="mt-[14px] pt-[12px] border-t border-t-sg-line-soft">
            <div className="flex items-center gap-[10px] flex-wrap text-[0.88rem]">
                <span className="text-sg-text-2">Server IP for Angel</span>
                {ip?.ip ? (
                    <>
                        <span className="font-mono font-semibold select-all">{ip.ip}</span>
                        <Button type="button" variant="secondary" size="xs" onClick={() => void copy()}>Copy</Button>
                        {copied && <span className="text-[0.76rem] text-sg-muted" role="status">{copied}</span>}
                    </>
                ) : (
                    <span className="text-sg-muted">not known yet{ip?.error ? `: ${ip.error}` : ''}</span>
                )}
            </div>
            {ip?.ip && (
                <Alert variant="soft" tone={differs ? 'loss' : 'muted'} className="mt-[10px]" role="status">
                    {differs
                        ? <><AlertTriangle size={16} /> Does not match the registered IP {ip.registered}. Angel may refuse real orders, exits included. Register {ip.ip} at Angel, then update ANGEL_CLIENT_PUBLIC_IP on the server.</>
                        : ip.registered
                            ? <><CheckCircle size={16} /> Matches the registered IP set on this server (ANGEL_CLIENT_PUBLIC_IP).</>
                            : <><AlertTriangle size={16} /> Add this IP to your Angel SmartAPI app, then set ANGEL_CLIENT_PUBLIC_IP to it on the server so a change is noticed.</>}
                </Alert>
            )}
            {ip?.ip && (
                <div className="flex items-center gap-[10px] flex-wrap mt-[10px] text-[0.8rem] text-sg-muted">
                    <Button type="button" variant="secondary" size="xs" disabled={testing} onClick={() => void runTest()}>
                        {testing ? 'Testing…' : 'Test with Angel'}
                    </Button>
                    <span>Sends no order: asks Angel to cancel an order that does not exist.</span>
                    {testError && <span className="text-sg-loss" role="alert">{testError}</span>}
                </div>
            )}
            {ip?.ip && ip.test && !testing && <TestResult test={ip.test} ip={ip.ip} />}
            {ip?.previous && (
                <p className="mt-[8px] text-[0.8rem] text-sg-muted">
                    IP changed{ip.changed_at ? ` ${new Date(ip.changed_at).toLocaleString('en-IN', { timeZone: 'Asia/Kolkata' })}` : ''}, before: {ip.previous}
                </p>
            )}
            {ip?.ip && ip.error && <p className="mt-[8px] text-[0.8rem] text-sg-muted">Last check failed ({ip.error}); showing the last known IP.</p>}
        </div>
    );
}
