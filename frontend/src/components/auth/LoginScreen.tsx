import { useState, useRef, useCallback, useEffect } from 'react';
import { useNavigate, useLocation } from 'react-router-dom';
import { useAuthStore } from '../../store/useAuthStore';
import { Button } from '@/components/ui/button';
import { fingerprintAvailable, webauthnSupported, unlockWithFingerprint } from '../../services/webauthn';

const LEN = 6;

type Mode = 'pin' | 'finger';

/** True when the app runs as an installed PWA (standalone window), not a
 *  browser tab. iOS Safari uses navigator.standalone; others display-mode. */
function isStandalonePWA(): boolean {
    if (typeof window === 'undefined') return false;
    const iosStandalone = (window.navigator as unknown as { standalone?: boolean }).standalone;
    return !!iosStandalone || window.matchMedia?.('(display-mode: standalone)').matches === true;
}

/** Full-screen unlock. As an installed PWA with a registered fingerprint it
 *  opens in fingerprint mode and auto-prompts; in a browser tab it shows the
 *  6-digit PIN with fingerprint as a tap button. PIN is always a fallback. */
export function LoginScreen() {
    const login = useAuthStore(s => s.login);
    const acceptToken = useAuthStore(s => s.acceptToken);
    const error = useAuthStore(s => s.error);

    const [mode, setMode] = useState<Mode>('pin');
    const [canFinger, setCanFinger] = useState(false);
    const [digits, setDigits] = useState<string[]>(() => Array(LEN).fill(''));
    const [busy, setBusy] = useState(false);
    const [fingerBusy, setFingerBusy] = useState(false);
    const [fingerErr, setFingerErr] = useState('');
    const boxes = useRef<Array<HTMLInputElement | null>>([]);
    const autoRan = useRef(false);
    const nav = useNavigate();
    const loc = useLocation();

    const goAfterAuth = useCallback(() => {
        const to = (loc.state as { from?: string } | null)?.from || '/';
        nav(to, { replace: true });
    }, [loc.state, nav]);

    // Attempt a fingerprint unlock. `silent` suppresses the error message for the
    // auto-prompt, which some browsers reject without a user gesture — there we
    // just fall back to the tap button rather than flashing a failure.
    const attemptFinger = useCallback(async (silent: boolean) => {
        setFingerBusy(true);
        setFingerErr('');
        try {
            const token = await unlockWithFingerprint();
            acceptToken(token);
            goAfterAuth();
        } catch {
            if (!silent) setFingerErr('Fingerprint unlock failed — use your PIN');
        } finally {
            setFingerBusy(false);
        }
    }, [acceptToken, goAfterAuth]);

    // Detect a registered device. Only when running as an installed PWA
    // (standalone window) do we default to fingerprint mode and auto-prompt —
    // Chrome blocks the gesture-less auto-prompt in a plain tab anyway, which
    // left a dead "Waiting for fingerprint…" wait. In a tab we show the PIN
    // first and keep fingerprint as a tap button.
    useEffect(() => {
        let alive = true;
        if (!webauthnSupported()) return;
        fingerprintAvailable().then(ok => {
            if (!alive || !ok) return;
            setCanFinger(true);
            if (!isStandalonePWA()) return; // tab: PIN first, no auto-prompt
            setMode('finger');
            if (!autoRan.current) {
                autoRan.current = true;
                attemptFinger(true);
            }
        });
        return () => { alive = false; };
    }, [attemptFinger]);

    const submit = useCallback(async (pin: string) => {
        if (pin.length !== LEN || busy) return;
        setBusy(true);
        try {
            await login(pin);
            goAfterAuth();
        } catch {
            setDigits(Array(LEN).fill(''));
            boxes.current[0]?.focus();
        } finally {
            setBusy(false);
        }
    }, [busy, login, goAfterAuth]);

    const setAt = (i: number, val: string) => {
        setDigits(prev => {
            const next = [...prev];
            next[i] = val;
            if (next.every(d => d !== '')) submit(next.join(''));
            return next;
        });
    };

    const onChange = (i: number, raw: string) => {
        const only = raw.replace(/\D/g, '');
        if (!only) { setAt(i, ''); return; }
        if (only.length > 1) { // paste / fast type: spread across boxes
            const chars = only.slice(0, LEN - i).split('');
            setDigits(prev => {
                const next = [...prev];
                chars.forEach((c, k) => { next[i + k] = c; });
                const last = Math.min(i + chars.length, LEN - 1);
                boxes.current[last]?.focus();
                if (next.every(d => d !== '')) submit(next.join(''));
                return next;
            });
            return;
        }
        setAt(i, only);
        if (i < LEN - 1) boxes.current[i + 1]?.focus();
    };

    const onKeyDown = (i: number, e: React.KeyboardEvent<HTMLInputElement>) => {
        if (e.key === 'Backspace' && !digits[i] && i > 0) {
            boxes.current[i - 1]?.focus();
            setAt(i - 1, '');
            e.preventDefault();
        } else if (e.key === 'ArrowLeft' && i > 0) {
            boxes.current[i - 1]?.focus();
        } else if (e.key === 'ArrowRight' && i < LEN - 1) {
            boxes.current[i + 1]?.focus();
        }
    };

    return (
        <div className="flex min-h-[100dvh] items-center justify-center bg-sg-bg px-[16px] font-sans">
            <div className="flex w-full max-w-[360px] flex-col items-center gap-[20px]">
                {mode === 'finger' ? (
                    <>
                        <div className="text-center">
                            <div className="text-[1.25rem] font-semibold text-sg-text">Unlock</div>
                            <div className="mt-[4px] text-[0.85rem] text-sg-muted">Use your fingerprint to continue</div>
                        </div>

                        <button
                            type="button"
                            onClick={() => attemptFinger(false)}
                            disabled={fingerBusy}
                            aria-label="Unlock with fingerprint"
                            className="flex h-[96px] w-[96px] items-center justify-center rounded-full border border-sg-line
                                       bg-sg-surface text-sg-accent transition-colors hover:border-sg-accent
                                       focus:outline-none focus:ring-2 focus:ring-sg-accent/40 disabled:opacity-60"
                        >
                            <FingerprintIcon size={52} />
                        </button>

                        <div className="h-[1.1rem] text-[0.82rem] text-sg-muted">
                            {fingerBusy ? 'Waiting for fingerprint…' : 'Tap to try again'}
                        </div>
                        {fingerErr && <div className="text-[0.8rem] text-sg-loss">{fingerErr}</div>}

                        <button
                            type="button"
                            onClick={() => { setFingerErr(''); setMode('pin'); }}
                            className="text-[0.85rem] text-sg-muted underline-offset-2 transition-colors hover:text-sg-text hover:underline"
                        >
                            Use PIN instead
                        </button>
                    </>
                ) : (
                    <>
                        <div className="text-center">
                            <div className="text-[1.25rem] font-semibold text-sg-text">Dashboard locked</div>
                            <div className="mt-[4px] text-[0.85rem] text-sg-muted">Enter your 6-digit PIN</div>
                        </div>

                        <div className="flex gap-[10px]" role="group" aria-label="6-digit PIN">
                            {digits.map((d, i) => (
                                <input
                                    key={i}
                                    ref={el => { boxes.current[i] = el; }}
                                    type="password"
                                    inputMode="numeric"
                                    autoComplete="one-time-code"
                                    autoFocus={i === 0}
                                    maxLength={1}
                                    value={d}
                                    disabled={busy}
                                    onChange={e => onChange(i, e.target.value)}
                                    onKeyDown={e => onKeyDown(i, e)}
                                    onFocus={e => e.target.select()}
                                    aria-label={`Digit ${i + 1}`}
                                    aria-invalid={!!error}
                                    className={[
                                        'h-[52px] w-[46px] rounded-[10px] border bg-sg-surface text-center text-[1.4rem]',
                                        'font-semibold text-sg-text outline-none transition-colors',
                                        'focus:border-sg-accent focus:ring-2 focus:ring-sg-accent/40',
                                        error ? 'border-sg-loss' : 'border-sg-line',
                                    ].join(' ')}
                                />
                            ))}
                        </div>

                        {error && <div className="text-[0.8rem] text-sg-loss">{error}</div>}

                        <Button
                            type="button"
                            variant="default"
                            size="md"
                            disabled={busy || digits.some(d => !d)}
                            onClick={() => submit(digits.join(''))}
                            className="w-full"
                        >
                            {busy ? 'Unlocking…' : 'Unlock'}
                        </Button>

                        {canFinger && (
                            <button
                                type="button"
                                onClick={() => { setMode('finger'); attemptFinger(false); }}
                                className="mt-[2px] flex items-center gap-[8px] text-[0.85rem] text-sg-muted transition-colors hover:text-sg-text"
                            >
                                <FingerprintIcon size={18} />
                                Use fingerprint
                            </button>
                        )}
                    </>
                )}
            </div>
        </div>
    );
}

function FingerprintIcon({ size = 18 }: { size?: number }) {
    return (
        <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor"
            strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d="M12 10a2 2 0 0 0-2 2c0 1.5.5 3-1 5" />
            <path d="M12 10a2 2 0 0 1 2 2c0 2 .5 4 2 5.5" />
            <path d="M8.5 6.5A6 6 0 0 1 18 11c0 2 .5 4 1.5 5.5" />
            <path d="M5 11a7 7 0 0 1 2-5" />
            <path d="M12 12c0 3-.5 5.5-2 7.5" />
        </svg>
    );
}
