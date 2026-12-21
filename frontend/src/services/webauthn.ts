import { create, get, supported } from '@github/webauthn-json';
import { authFetch } from './authFetch';

// Fingerprint (WebAuthn) unlock. The server speaks standard WebAuthn JSON
// (base64url); @github/webauthn-json converts it to/from the ArrayBuffers the
// browser credential API needs, so we pass server payloads straight through.

const BASE = import.meta.env.VITE_API_URL || '';

/** Browser has the WebAuthn credential API at all. */
export function webauthnSupported(): boolean {
    try {
        return supported();
    } catch {
        return false;
    }
}

/** A platform authenticator (fingerprint / Face ID / Windows Hello) is present. */
export async function platformAuthenticatorAvailable(): Promise<boolean> {
    try {
        if (!webauthnSupported()) return false;
        return await PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable();
    } catch {
        return false;
    }
}

/** Whether a device is already registered (shows the unlock button). */
export async function fingerprintAvailable(): Promise<boolean> {
    try {
        const r = await fetch(`${BASE}/api/auth/webauthn/available`);
        if (!r.ok) return false;
        return !!(await r.json()).available;
    } catch {
        return false;
    }
}

/** Enroll this device's authenticator. Requires a live PIN session. */
export async function registerDevice(): Promise<void> {
    const b = await authFetch(`${BASE}/api/auth/webauthn/register/begin`, { method: 'POST' });
    if (!b.ok) throw new Error('register begin failed');
    const options = await b.json(); // { publicKey: {...} }
    const cred = await create(options);
    const f = await authFetch(`${BASE}/api/auth/webauthn/register/finish`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(cred),
    });
    if (!f.ok) throw new Error('register finish failed');
}

/** Unlock with the fingerprint. Returns a session token, or throws. */
export async function unlockWithFingerprint(): Promise<string> {
    const b = await fetch(`${BASE}/api/auth/webauthn/login/begin`, { method: 'POST' });
    if (b.status === 404) throw new Error('no device');
    if (!b.ok) throw new Error('login begin failed');
    const { cid, options } = await b.json();
    const assertion = await get(options);
    const f = await fetch(`${BASE}/api/auth/webauthn/login/finish?cid=${encodeURIComponent(cid)}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(assertion),
    });
    if (!f.ok) throw new Error('unlock failed');
    return (await f.json()).token as string;
}

export interface WebAuthnDevice { id: string; added_at?: string }

export async function listDevices(): Promise<WebAuthnDevice[]> {
    try {
        const r = await authFetch(`${BASE}/api/auth/webauthn/devices`);
        if (!r.ok) return [];
        return (await r.json()).devices ?? [];
    } catch {
        return [];
    }
}

export async function removeDevice(id: string): Promise<void> {
    await authFetch(`${BASE}/api/auth/webauthn/devices/remove?id=${encodeURIComponent(id)}`, { method: 'POST' });
}
