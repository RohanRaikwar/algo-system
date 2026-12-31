import { useState } from 'react';
import { AlertTriangle, CheckCircle } from 'lucide-react';
import { Alert } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import type { LotSetting } from '../../types/ws';

/** Bound used while the exchange limit is unknown (model.MaxLotsPerTrade). */
const generalMax = 50;

export type Lots = Record<string, number>;

export const maxLotsOf = (s: LotSetting) => Math.min(generalMax, s.max_lots || generalMax);

/** The typed lots, or why they cannot be saved. */
export function readLots(settings: LotSetting[], typed: Record<string, string>, current: Lots): { lots: Lots; error: string } {
    const lots: Lots = { ...current };
    for (const s of settings) {
        const text = (typed[s.index] ?? '').trim();
        if (text === '') continue;
        const n = Number(text);
        const max = maxLotsOf(s);
        if (!Number.isInteger(n) || n < 1 || n > max) return { lots: current, error: `${s.index}: enter whole lots from 1 to ${max}` };
        lots[s.index] = n;
    }
    return { lots, error: '' };
}

/** Indexes whose lots go up, e.g. "SENSEX 1 → 2". */
export const raisedLots = (before: Lots, after: Lots): string[] =>
    Object.keys(after).filter(k => after[k] > (before[k] ?? 1)).map(k => `${k} ${before[k] ?? 1} → ${after[k]}`);

const day = (iso: string) => new Date(`${iso}T00:00:00+05:30`).toLocaleDateString('en-IN', { timeZone: 'Asia/Kolkata', day: 'numeric', month: 'short' });

interface Props {
    /** The engine's view: indexes, lot sizes, limits. Absent while it is not running. */
    settings?: LotSetting[];
    /** The saved lots; an index missing here trades 1 lot. */
    saved: Lots;
    realOn: boolean;
    disabled: boolean;
    /** Saves; rejects with the reason. */
    onSave: (lots: Lots) => Promise<void>;
}

/** Lots per new trade for each index, one number for paper and real orders. */
export function LotsCard({ settings, saved, realOn, disabled, onSave }: Props) {
    const [typed, setTyped] = useState<Record<string, string>>({});
    const [confirm, setConfirm] = useState<string[]>([]);
    const [saving, setSaving] = useState(false);
    const [error, setError] = useState('');
    const [done, setDone] = useState(false);

    const rows = settings ?? [];
    const current: Lots = Object.fromEntries(rows.map(s => [s.index, saved[s.index] ?? 1]));
    const next = readLots(rows, typed, { ...saved, ...current });
    const changed = rows.some(s => next.lots[s.index] !== current[s.index]);

    const save = async (confirmed: boolean) => {
        const raised = raisedLots(current, next.lots);
        if (realOn && raised.length > 0 && !confirmed) {
            setConfirm(raised);
            return;
        }
        setConfirm([]);
        setSaving(true);
        setError('');
        try {
            await onSave(next.lots);
            setTyped({});
            setDone(true);
        } catch (e) {
            setError(`Lots not changed: ${e instanceof Error ? e.message : 'save failed'}`);
        } finally {
            setSaving(false);
        }
    };

    return (
        <Card variant="settings" render={<section />} aria-labelledby="lots-title">
            <h3 id="lots-title" className="text-[1rem] font-semibold">Lots per trade</h3>
            <p className="mt-[4px] max-w-[60ch] text-sg-muted text-[0.86rem] leading-[1.5]">
                Used for new trades, paper and real alike. An open trade keeps its size. The lot size comes from
                Angel's instrument file.
            </p>
            {rows.length === 0 ? (
                <Alert variant="soft" tone="muted" className="mt-[14px]" role="status">
                    <AlertTriangle size={16} /> Waiting for the strategy engine.
                </Alert>
            ) : (
                <ul className="mt-[12px] list-none">
                    {rows.map(s => {
                        const lots = next.lots[s.index];
                        return (
                            <li key={s.index} className="flex items-center justify-between gap-[16px] py-[9px] border-b border-b-sg-line-soft text-[0.88rem] last:[border-bottom:none]">
                                <label htmlFor={`lots-${s.index}`}>
                                    <span className="font-semibold">{s.index}</span>
                                    <span className="block text-[0.78rem] text-sg-muted">
                                        {s.lot_size
                                            ? <>{lots} × {s.lot_size} = {lots * s.lot_size} quantity{s.expiry ? ` (${day(s.expiry)} expiry)` : ''}, max {maxLotsOf(s)} lots</>
                                            : 'Lot size unknown: buys are refused until the instrument file loads'}
                                    </span>
                                </label>
                                <Input
                                    id={`lots-${s.index}`}
                                    variant="form"
                                    className="w-[84px]"
                                    type="number"
                                    inputMode="numeric"
                                    min={1}
                                    max={maxLotsOf(s)}
                                    step={1}
                                    value={typed[s.index] ?? String(current[s.index])}
                                    disabled={disabled || saving || confirm.length > 0}
                                    onChange={e => { setDone(false); setError(''); setTyped({ ...typed, [s.index]: e.target.value }); }}
                                />
                            </li>
                        );
                    })}
                </ul>
            )}
            {confirm.length > 0 ? (
                <div className="flex items-center gap-[10px] flex-wrap mt-[12px] p-[12px] border border-solid border-sg-line rounded-ctrl bg-sg-surface text-[0.86rem]">
                    <p className="flex-[1_1_260px] text-sg-text-2">Real orders are ON. New trades will spend more real money: {confirm.join(', ')} lots. Save?</p>
                    <Button variant="secondary" size="md" onClick={() => setConfirm([])}>Keep as it is</Button>
                    <Button variant="default" size="md" className="border border-solid border-transparent" onClick={() => void save(true)}>Save more lots</Button>
                </div>
            ) : rows.length > 0 && (
                <Button className="mt-[12px]" variant="secondary" size="md" disabled={disabled || saving || !changed || next.error !== ''} onClick={() => void save(false)}>
                    {saving ? 'Saving…' : 'Save lots'}
                </Button>
            )}
            {(error || next.error) && (
                <Alert variant="inline" tone="loss" className="mt-[12px]" role="alert"><AlertTriangle size={14} /> {error || next.error}</Alert>
            )}
            {done && !error && <Alert variant="inline" tone="muted" className="mt-[12px]" role="status"><CheckCircle size={14} /> Saved for new trades</Alert>}
        </Card>
    );
}
