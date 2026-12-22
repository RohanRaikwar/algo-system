import { CheckCircle, XCircle } from 'lucide-react';
import type { TelegramMessage } from '../../services/api';
import { Badge, type BadgeTone } from '@/components/ui/badge';
import { Card } from '@/components/ui/card';
import { summaryLabel, summaryValue } from '../signals/classes';
import { istDay, type EventTone } from './timeline';

/** Verdict → badge tone and a plain-words label. */
export const VERDICT: Record<string, { tone: BadgeTone; label: string }> = {
    SENT: { tone: 'profit', label: 'Call taken' },
    FOLLOW_UP: { tone: 'accent', label: 'Follow-up' },
    DISAGREE: { tone: 'loss', label: 'Readers disagree' },
    REFUSED: { tone: 'warn', label: 'Refused' },
    ERROR: { tone: 'loss', label: 'Error' },
    NOISE: { tone: 'muted', label: 'Noise' },
    SKIPPED: { tone: 'muted', label: 'Skipped' },
    CONTEXT: { tone: 'muted', label: 'In trade context' },
    LLM_STALE: { tone: 'warn', label: 'LLM too slow' },
    AUDIT_DISAGREE: { tone: 'warn', label: 'Fast exit: LLM disagrees' },
    AMBIGUOUS_EXIT: { tone: 'loss', label: 'Exit not acted on: which call?' },
    LATE_EXIT: { tone: 'loss', label: 'Exit came too late: not acted on' },
    OLD: { tone: 'muted', label: 'Too old' },
};

/** Lexicon phrases learnt from the LLM's reads: "3 learned · 12 learning · 1 demoted". */
export function learnText(l: { learned: number; candidates: number; rejected: number }): string {
    return `${l.learned} learned · ${l.candidates} learning${l.rejected ? ` · ${l.rejected} demoted` : ''}`;
}

export function queueSize(q?: Record<string, number>): number {
    return q ? Object.values(q).reduce((a, b) => a + b, 0) : 0;
}

/** "2 waiting (exit 1, noise 1) · 1 running" */
// kTokens shows a token count short: 182k, 1.2M, 950.
export function kTokens(n: number): string {
    if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
    if (n >= 1000) return `${Math.round(n / 1000)}k`;
    return String(n);
}

export function queueText(q?: Record<string, number>, running?: number): string {
    const n = queueSize(q);
    const parts = q ? Object.entries(q).map(([k, v]) => `${k} ${v}`).join(', ') : '';
    const run = running ? ` · ${running} running` : '';
    return n ? `${n} waiting (${parts})${run}` : `empty${run}`;
}

/** Verdicts hidden by "Only trade messages". */
export const QUIET = new Set(['NOISE', 'SKIPPED', 'OLD', 'CONTEXT']);

/** A real timestamp (Go sends year 1 for "never"). */
export function has(ts?: string): boolean {
    if (!ts) return false;
    const d = new Date(ts);
    return !Number.isNaN(d.getTime()) && d.getFullYear() >= 2000;
}

export function time(ts?: string): string {
    if (!ts) return '—';
    const d = new Date(ts);
    if (Number.isNaN(d.getTime()) || d.getFullYear() < 2000) return '—';
    return d.toLocaleTimeString('en-IN', { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false, timeZone: 'Asia/Kolkata' });
}

export function ago(ts?: string): string {
    if (!ts) return 'never';
    const s = Math.round((Date.now() - new Date(ts).getTime()) / 1000);
    if (Number.isNaN(s) || s < 0 || s > 86400 * 30) return 'never';
    if (s < 60) return `${s}s ago`;
    if (s < 3600) return `${Math.floor(s / 60)}m ago`;
    return `${Math.floor(s / 3600)}h ago`;
}

export function StatePill({ ok, okText, badText }: { ok: boolean; okText: string; badText: string }) {
    return (
        <Badge tone={ok ? 'profit' : 'loss'}>
            {ok ? <CheckCircle size={13} /> : <XCircle size={13} />} {ok ? okText : badText}
        </Badge>
    );
}

export function Field({ label, value, tone }: { label: string; value: string; tone?: string }) {
    return (
        <Card variant="summary-surface">
            <div className={summaryLabel}>{label}</div>
            <div className={summaryValue(tone, true)} title={value}>{value}</div>
        </Card>
    );
}

export const TONE_DOT: Record<EventTone, string> = {
    profit: 'bg-sg-profit',
    loss: 'bg-sg-loss',
    warn: 'bg-sg-warn',
    accent: 'bg-sg-accent',
    muted: 'bg-sg-faint',
};

export function msgKey(m: TelegramMessage): string {
    return `${m.chat_id}:${m.msg_id}`;
}

/** "Today", "Yesterday" or "29 Nov 2026" for an IST day "2026-11-29". */
export function dayLabel(day: string): string {
    const today = istDay(new Date().toISOString());
    const yesterday = istDay(new Date(Date.now() - 86400_000).toISOString());
    if (day === today) return 'Today';
    if (day === yesterday) return 'Yesterday';
    const d = new Date(`${day}T00:00:00Z`);
    return d.toLocaleDateString('en-IN', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' });
}
