import { useEffect, useRef, useState } from 'react';
import { ArrowUp, Lock, Plus, Settings2, Trash2 } from 'lucide-react';
import { fetchLLMSettings, saveLLMSettings, testLLMCompany, type LLMCompany, type LLMSettings } from '../../services/api';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogBody, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { NativeSelect } from '@/components/ui/native-select';
import { Spinner } from '@/components/ui/spinner';
import { Switch } from '@/components/ui/switch';
import { KeyCheck } from './KeyCheck';
import { ModelPicker } from './ModelPicker';
import { ModelLists, applyPick, freeName, hostOf, keyTag, trialText, type ModelPick } from './llmModels';

/** Most companies the backend takes (llmconf.MaxCompanies). */
export const MAX_COMPANIES = 9;

/** Companies with an OpenAI-compatible API. "Other" starts empty. */
export const PRESETS: { name: string; url: string }[] = [
    { name: 'Cerebras', url: 'https://api.cerebras.ai/v1' },
    { name: 'Groq', url: 'https://api.groq.com/openai/v1' },
    { name: 'Gemini', url: 'https://generativelanguage.googleapis.com/v1beta/openai' },
    { name: 'OpenRouter', url: 'https://openrouter.ai/api/v1' },
    { name: 'SambaNova', url: 'https://api.sambanova.ai/v1' },
    { name: 'Mistral', url: 'https://api.mistral.ai/v1' },
    { name: 'Other', url: '' },
];

/** A limit from its input: blank = not set (undefined), null = not a number above 0. */
export function limitOf(input: string): number | undefined | null {
    const v = input.replace(/[,\s]/g, '');
    if (v === '') return undefined;
    if (!/^\d{1,9}$/.test(v) || Number(v) === 0) return null;
    return Number(v);
}

type KeyRow = Pick<LLMCompany, 'id' | 'name' | 'url' | 'key' | 'key_from' | 'key_last4'>;

/** Names of companies with different keys at one address: they rest together. Models of one key do not. */
export function sharedAddress(companies: KeyRow[]): string[] {
    const by = new Map<string, KeyRow[]>();
    for (const c of companies) {
        const h = hostOf(c.url);
        if (h) by.set(h, [...(by.get(h) ?? []), c]);
    }
    return [...by.values()].filter(l => new Set(l.map(c => keyTag(c, companies)).filter(Boolean)).size > 1).flat().map(c => c.name);
}

const LIMITS = [
    { key: 'rpm', label: 'Requests / minute', blank: '30' },
    { key: 'tpm', label: 'Tokens / minute', blank: '8000' },
    { key: 'rpd', label: 'Requests / day', blank: 'unknown' },
    { key: 'tpd', label: 'Tokens / day', blank: 'unknown' },
] as const;

type LimitKey = (typeof LIMITS)[number]['key'];

/** A company in the form: limits as typed, and a stable React key. */
interface Row extends Omit<LLMCompany, LimitKey> {
    row: number;
    limits: Record<LimitKey, string>;
}

/** The company to send, null while no model is chosen or a limit is not a number. */
function companyOf(r: Row): LLMCompany | null {
    if (!r.model.trim()) return null;
    const c: LLMCompany = { id: r.id, name: r.name, url: r.url, model: r.model, key: r.key || undefined, key_from: r.key_from, reasoning: r.reasoning || undefined, off: r.off || undefined };
    for (const { key } of LIMITS) {
        const n = limitOf(r.limits[key]);
        if (n === null) return null;
        c[key] = n;
    }
    return c;
}

type TestState = { busy?: boolean; ok?: boolean; text?: string };

/**
 * "Manage" on the LLM reader card: the LLM companies, their keys and limits.
 * They are saved in MEGA, never in the env or Redis, and apply without a
 * restart. The gateway never sends a saved key back.
 */
export function LLMManager({ onSaved, pick, onPicked }: {
    onSaved?: () => void;
    /** A model chosen in Test models: opens the window with it filled in, not saved. */
    pick?: ModelPick | null;
    onPicked?: () => void;
}) {
    const [open, setOpen] = useState(false);
    const [view, setView] = useState<LLMSettings | null>(null);
    const [on, setOn] = useState(true);
    const [rest, setRest] = useState('15');
    const [rows, setRows] = useState<Row[]>([]);
    const [tests, setTests] = useState<Record<number, TestState>>({});
    const [loading, setLoading] = useState(false);
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState('');
    const [done, setDone] = useState('');
    const nextRow = useRef(1);
    const lists = useRef(new ModelLists());

    useEffect(() => {
        if (pick) setOpen(true);
    }, [pick]);

    const show = (s: LLMSettings) => {
        setView(s);
        setOn(s.on);
        setRest(String(s.rest_min));
        setTests({});
        setRows(s.companies.map(c => ({
            ...c, key: '', row: nextRow.current++,
            limits: { rpm: String(c.rpm ?? ''), tpm: String(c.tpm ?? ''), rpd: String(c.rpd ?? ''), tpd: String(c.tpd ?? '') },
        })));
    };

    useEffect(() => {
        if (!open) return;
        let alive = true;
        setLoading(true);
        setView(null);
        setError('');
        setDone('');
        fetchLLMSettings()
            .then(s => {
                if (!alive) return;
                show(s);
                if (!pick) return;
                const next = applyPick(s.companies, pick, MAX_COMPANIES);
                if (typeof next === 'string') return setError(next);
                show({ ...s, companies: next });
                setDone('Not saved yet. Check the limits (many companies set them per model), then press Save.');
            })
            .catch(e => alive && setError(e instanceof Error ? e.message : String(e)))
            .finally(() => alive && setLoading(false));
        return () => {
            alive = false;
            setRows([]); // a typed key does not stay in memory
            lists.current = new ModelLists();
            onPicked?.();
        };
        // eslint-disable-next-line react-hooks/exhaustive-deps -- pick is read once, when the window opens
    }, [open]);

    const update = (row: number, patch: Partial<Row>) => {
        setDone('');
        setTests(t => ({ ...t, [row]: {} }));
        setRows(l => l.map(r => (r.row === row ? { ...r, ...patch } : r)));
    };
    const add = (p: { name: string; url: string }) =>
        setRows(l => {
            // Another model of a company already here takes its key.
            const same = p.url ? l.find(r => hostOf(r.url) === hostOf(p.url)) : undefined;
            return [...l, {
                row: nextRow.current++, id: '', name: p.url ? freeName(p.name, l.map(r => r.name)) : '', url: same?.url ?? p.url, model: '',
                key: same?.key ?? '', key_from: same ? same.id || same.key_from : undefined,
                limits: { rpm: '', tpm: '', rpd: '', tpd: '' },
            }];
        });
    const moveUp = (row: number) => {
        setDone('');
        setRows(l => {
            const i = l.findIndex(r => r.row === row);
            return i < 1 ? l : [...l.slice(0, i - 1), l[i], l[i - 1], ...l.slice(i + 1)];
        });
    };

    const restMin = /^\d{1,4}$/.test(rest) && Number(rest) <= 1440 ? Number(rest) : null;
    const companies = rows.map(companyOf);
    const valid = restMin !== null && companies.every(c => c !== null);
    const shared = sharedAddress(rows);

    const test = async (r: Row) => {
        const c = companyOf(r);
        if (!c) return;
        setTests(t => ({ ...t, [r.row]: { busy: true } }));
        let out: TestState;
        try {
            const res = await testLLMCompany(c);
            out = { ok: res.ok, text: res.ok ? `Works · ${trialText(res, c)}` : res.error || 'failed' };
        } catch (e) {
            out = { ok: false, text: e instanceof Error ? e.message : String(e) };
        }
        setTests(t => (t[r.row]?.busy ? { ...t, [r.row]: out } : t)); // edited meanwhile: the result is about other settings
    };

    const save = async () => {
        if (!view || !valid) return;
        setBusy(true);
        setError('');
        setDone('');
        try {
            show(await saveLLMSettings({ version: view.version, on, rest_min: restMin!, companies: companies as LLMCompany[] }));
            setDone('Saved in MEGA. Used within a few seconds, no restart.');
            onSaved?.();
        } catch (e) {
            setError(e instanceof Error ? e.message : String(e));
        } finally {
            setBusy(false);
        }
    };

    const label = 'flex flex-col gap-[4px] text-[0.74rem] text-sg-muted min-w-0';
    const input = 'h-[32px] text-[0.82rem]';

    return (
        <>
            <Button variant="secondary" size="sm" onClick={() => setOpen(true)} className="gap-[6px]" aria-label="Manage LLM companies">
                <Settings2 size={15} /> Manage
            </Button>
            <Dialog open={open} onOpenChange={setOpen}>
                <DialogContent aria-labelledby="llm-companies-title" showCloseButton className="w-[660px]">
                    <DialogHeader>
                        <DialogTitle id="llm-companies-title">LLM companies</DialogTitle>
                        <DialogDescription>
                            The first free company in this list reads. At a rate limit it rests and the next free one takes over.
                        </DialogDescription>
                    </DialogHeader>
                    <DialogBody className="gap-[14px]">
                        {loading && <div className="flex items-center gap-[8px] text-sg-muted"><Spinner size={18} /> Reading from MEGA…</div>}
                        {view?.problem && <div className="text-[0.82rem] text-sg-warn break-words">Nothing can be saved: {view.problem}</div>}
                        {view && (
                            <>
                                <div className="flex flex-wrap items-center gap-x-[24px] gap-y-[10px] text-[0.84rem]">
                                    <label className="flex items-center gap-[8px] cursor-pointer">
                                        <Switch checked={on} onCheckedChange={v => { setOn(v); setDone(''); }} aria-label="LLM reader on" />
                                        LLM reader {on ? 'on' : 'off (built-in rules only)'}
                                    </label>
                                    <label className="flex items-center gap-[8px]" title="Used when the company's error does not say how long to wait. If it does, its own time counts.">
                                        Rest after a limit error
                                        <Input value={rest} inputMode="numeric" onChange={e => { setRest(e.target.value); setDone(''); }} aria-label="Rest in minutes"
                                            aria-invalid={restMin === null} className={cn('w-[64px] h-[30px] tabular-nums text-[0.8rem]', restMin === null && 'border-sg-loss')} />
                                        min
                                    </label>
                                </div>

                                {rows.length === 0 && <div className="text-[0.84rem] text-sg-muted">No company yet: messages are read by the built-in rules only. Add one below.</div>}
                                {rows.map((r, i) => {
                                    const t = tests[r.row];
                                    return (
                                        <div key={r.row} className={cn('rounded-ctrl border border-sg-line p-[10px] flex flex-col gap-[10px]', r.off && 'opacity-70')}>
                                            <div className="flex items-center gap-[10px]">
                                                <Input value={r.name} onChange={e => update(r.row, { name: e.target.value })} placeholder="Company name" aria-label="Company name" className={cn(input, 'font-semibold flex-1 min-w-0')} />
                                                {i > 0 && (
                                                    <Button variant="ghost" size="icon-32" aria-label={`Move ${r.name || 'company'} up`} title="Move up: the first free one reads" onClick={() => moveUp(r.row)}>
                                                        <ArrowUp size={16} />
                                                    </Button>
                                                )}
                                                {r.off && <Badge tone="warn">Off</Badge>}
                                                <Switch checked={!r.off} onCheckedChange={v => update(r.row, { off: !v })} aria-label={`Use ${r.name || 'this company'}`} />
                                                <Button variant="ghost" size="icon-32" aria-label={`Remove ${r.name || 'company'}`} onClick={() => { setRows(l => l.filter(x => x.row !== r.row)); setDone(''); }}>
                                                    <Trash2 size={16} />
                                                </Button>
                                            </div>
                                            <div className="grid grid-cols-1 sm:grid-cols-2 gap-[10px]">
                                                <label className={label}>API address
                                                    <Input value={r.url} onChange={e => update(r.row, { url: e.target.value })} placeholder="https://api.example.com/v1" spellCheck={false} className={cn(input, 'font-mono')} />
                                                </label>
                                                <div className={label}><label className="contents"><span>Key (token)</span>
                                                    <Input type="password" autoComplete="new-password" value={r.key ?? ''} onChange={e => update(r.row, { key: e.target.value })} spellCheck={false}
                                                        placeholder={r.has_key ? `saved${r.key_last4 ? `, ends in ${r.key_last4}` : ''}` : r.key_from ? 'same key as the row above' : 'paste the key'} className={cn(input, 'font-mono')} />
                                                    </label>
                                                    <KeyCheck company={r} lists={lists.current} disabled={!view.editable} />
                                                </div>
                                                <div className={label}>Model
                                                    <ModelPicker value={r.model} company={r} lists={lists.current} disabled={!view.editable} onChange={model => update(r.row, { model })} />
                                                </div>
                                                <label className={label} title="Models that think before they answer are slow and can break the reply.">Thinking
                                                    <NativeSelect variant="form" value={r.reasoning ?? ''} onChange={e => update(r.row, { reasoning: e.target.value as Row['reasoning'] })} aria-label="Thinking">
                                                        <option value="">Automatic</option>
                                                        <option value="none">None</option>
                                                        <option value="low">Low</option>
                                                    </NativeSelect>
                                                </label>
                                            </div>
                                            <div className="grid grid-cols-2 sm:grid-cols-4 gap-[10px]">
                                                {LIMITS.map(l => (
                                                    <label key={l.key} className={label}>{l.label}
                                                        <Input value={r.limits[l.key]} inputMode="numeric" placeholder={l.blank} aria-invalid={limitOf(r.limits[l.key]) === null}
                                                            onChange={e => update(r.row, { limits: { ...r.limits, [l.key]: e.target.value } })}
                                                            className={cn(input, 'tabular-nums', limitOf(r.limits[l.key]) === null && 'border-sg-loss')} />
                                                    </label>
                                                ))}
                                            </div>
                                            <div className="flex items-center gap-[10px] text-[0.8rem] min-w-0">
                                                <Button variant="secondary" size="sm" disabled={t?.busy || !view.editable || !companyOf(r)} onClick={() => test(r)} title="Reads a sample call: uses one of the company's requests, trades nothing.">
                                                    {t?.busy ? 'Testing…' : 'Test'}
                                                </Button>
                                                {t?.text && <span className={cn('min-w-0 break-words', t.ok ? 'text-sg-profit' : 'text-sg-loss')}>{t.text}</span>}
                                            </div>
                                        </div>
                                    );
                                })}

                                {rows.length < MAX_COMPANIES && (
                                    <div className="flex flex-wrap items-center gap-[8px]">
                                        <span className="text-[0.72rem] font-semibold uppercase tracking-[0.04em] text-sg-faint">Add</span>
                                        {PRESETS.map(p => (
                                            <Button key={p.name} variant="secondary" size="sm" onClick={() => add(p)} className="gap-[4px]"><Plus size={14} />{p.name}</Button>
                                        ))}
                                    </div>
                                )}
                                {shared.length > 0 && (
                                    <div className="text-[0.78rem] text-sg-warn">
                                        {shared.join(' and ')} are different keys of one company: at a rate limit they rest together. Use one account per company, most companies ban extra accounts. Several models of one key rest one by one.
                                    </div>
                                )}
                                <p className="text-[0.74rem] text-sg-faint m-0">
                                    Take the limits from the company's own limits page. Empty per day: learnt when the company says so. Keys are saved in MEGA only and never shown again.
                                </p>
                            </>
                        )}
                        {error && <div className="text-[0.82rem] text-sg-loss break-words">{error}</div>}
                        {done && <div className="text-[0.82rem] text-sg-profit">{done}</div>}
                    </DialogBody>
                    <DialogFooter className="justify-between gap-[10px] flex-wrap">
                        <span className="flex items-center gap-[6px] text-[0.8rem] text-sg-muted">
                            {view?.editable && <><Lock size={14} /> Signed in</>}
                        </span>
                        <Button variant="default" size="md" disabled={busy || !valid || !view?.editable} onClick={save} title={rows.some(r => !r.model.trim()) ? 'Choose a model for every company first' : undefined}>
                            {busy ? 'Saving to MEGA…' : 'Save'}
                        </Button>
                    </DialogFooter>
                </DialogContent>
            </Dialog>
        </>
    );
}
