import { useEffect, useState } from 'react';
import { platformAuthenticatorAvailable, registerDevice } from '../../services/webauthn';

// A one-time, dismissible prompt to enroll this device's fingerprint, shown
// after login when the device has a platform authenticator and hasn't enrolled
// here yet. Enrolling lets this device unlock with a fingerprint next time.

const ENROLLED_KEY = 'fp-enrolled';   // this browser registered a credential
const DISMISS_KEY = 'fp-dismissed';   // user said "not now"

function flag(key: string): boolean {
    try { return localStorage.getItem(key) === '1'; } catch { return false; }
}
function setFlag(key: string) {
    try { localStorage.setItem(key, '1'); } catch { /* ignore */ }
}

export function FingerprintEnroll() {
    const [show, setShow] = useState(false);
    const [busy, setBusy] = useState(false);
    const [done, setDone] = useState(false);
    const [err, setErr] = useState('');

    useEffect(() => {
        let alive = true;
        if (flag(ENROLLED_KEY) || flag(DISMISS_KEY)) return;
        platformAuthenticatorAvailable().then(ok => { if (alive && ok) setShow(true); });
        return () => { alive = false; };
    }, []);

    if (!show) return null;

    const enroll = async () => {
        setBusy(true);
        setErr('');
        try {
            await registerDevice();
            setFlag(ENROLLED_KEY);
            setDone(true);
            setTimeout(() => setShow(false), 1600);
        } catch {
            setErr('Could not enable fingerprint. Try again.');
        } finally {
            setBusy(false);
        }
    };

    const dismiss = () => { setFlag(DISMISS_KEY); setShow(false); };

    return (
        <div className="fixed bottom-[16px] left-1/2 z-[60] w-[min(420px,calc(100vw-24px))] -translate-x-1/2
                        rounded-[14px] border border-sg-line bg-sg-surface p-[16px] shadow-lg font-sans">
            <div className="flex items-start gap-[12px]">
                <div className="mt-[2px] text-sg-accent">
                    <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor"
                        strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                        <path d="M12 10a2 2 0 0 0-2 2c0 1.5.5 3-1 5" />
                        <path d="M12 10a2 2 0 0 1 2 2c0 2 .5 4 2 5.5" />
                        <path d="M8.5 6.5A6 6 0 0 1 18 11c0 2 .5 4 1.5 5.5" />
                        <path d="M5 11a7 7 0 0 1 2-5" />
                    </svg>
                </div>
                <div className="flex-1">
                    <div className="text-[0.95rem] font-semibold text-sg-text">
                        {done ? 'Fingerprint enabled' : 'Unlock faster with your fingerprint'}
                    </div>
                    {!done && (
                        <div className="mt-[2px] text-[0.82rem] text-sg-muted">
                            Use this device's fingerprint to unlock next time. Your PIN still works.
                        </div>
                    )}
                    {err && <div className="mt-[4px] text-[0.8rem] text-sg-loss">{err}</div>}
                    {!done && (
                        <div className="mt-[12px] flex gap-[8px]">
                            <button
                                type="button"
                                onClick={enroll}
                                disabled={busy}
                                className="rounded-[8px] bg-sg-accent px-[14px] py-[7px] text-[0.85rem] font-medium text-white
                                           transition-opacity hover:opacity-90 disabled:opacity-60"
                            >
                                {busy ? 'Enabling…' : 'Enable'}
                            </button>
                            <button
                                type="button"
                                onClick={dismiss}
                                disabled={busy}
                                className="rounded-[8px] px-[14px] py-[7px] text-[0.85rem] text-sg-muted hover:text-sg-text"
                            >
                                Not now
                            </button>
                        </div>
                    )}
                </div>
            </div>
        </div>
    );
}
