import { useEffect, useRef, useState } from 'react';
import { FlaskConical, X } from 'lucide-react';
import { fetchLLMSettings, testLLMCompany, type LLMCompany, type LLMSettings, type LLMTrial } from '../../services/api';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogBody, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { NativeSelect } from '@/components/ui/native-select';
import { Spinner } from '@/components/ui/spinner';
import { Switch } from '@/components/ui/switch';
import { ModelPicker } from './ModelPicker';
import { ModelLists, SLOW_MS, differing, limitsText, readingText, seconds, tokensText, type ModelPick } from './llmModels';

const MAX_MODELS = 9;
const MAX_TEXT = 2000;

const SAMPLES = [
    { name: 'New call', text: 'BUY SENSEX 85000 CE ABOVE 320 SL 290 TGT 360/400', onCall: false },
    { name: 'Exit', text: 'bhai abhi sab nikal jao, cost pe', onCall: true },
    { name: 'Chat', text: 'Good morning everyone, market aaj sideways lag raha hai', onCall: false },
];

/** One model to test: a saved company, with its own model or another one. */
interface Item {
    key: string;
    company: LLMCompany;
    model: string;
    saved: boolean;
    use: boolean;
}

type Result = LLMTrial | 'busy';

/**
 * "Test models" on the LLM reader card: one message to several models at the
 * same time, with their time, tokens and what they read. It trades nothing.
 * The best one goes to Manage, where it is saved.
 */
export function LLMTest({ onUse }: { onUse: (p: ModelPick) => void }) {
    const [open, setOpen] = useState(false);
    const [view, setView] = useState<LLMSettings | null>(null);
    const [error, setError] = useState('');
    const [text, setText] = useState(SAMPLES[0].text);
    const [onCall, setOnCall] = useState(false);
    const [items, setItems] = useState<Item[]>([]);
    const [results, setResults] = useState<Record<string, Result>>({});
    const [addTo, setAddTo] = useState('');
    const lists = useRef(new ModelLists());
    const run = useRef(0); // answers of an older test are dropped

    useEffect(() => {
        if (!open) return;
        let alive = true;
        setView(null);
        setError('');
        setItems([]);
        setResults({});
        lists.current = new ModelLists();
        fetchLLMSettings().then(s => {
            if (!alive) return;
            setView(s);
            setAddTo(s.companies[0]?.id ?? '');
            setItems(s.companies.map(c => ({ key: c.id, company: c, model: c.model, saved: true, use: true })));
        }).catch(e => alive && setError(e instanceof Error ? e.message : String(e)));
        return () => {
            alive = false;
            run.current++;
        };
    }, [open]);

    const chosen = items.filter(i => i.use);
    const busy = Object.values(results).includes('busy');
    const change = () => { run.current++; setResults({}); };

    const send = () => {
        const id = ++run.current;
        setResults(Object.fromEntries(chosen.map(i => [i.key, 'busy' as const])));
        for (const i of chosen) {
            const { id: companyId, name, url, reasoning } = i.company;
            testLLMCompany({ id: companyId, name, url, model: i.model, reasoning: i.saved ? reasoning : undefined }, text, onCall)
                .catch((e): LLMTrial => ({ ok: false, error: e instanceof Error ? e.message : String(e) }))
                .then(r => run.current === id && setResults(all => ({ ...all, [i.key]: r })));
        }
    };

    const addModel = (model: string) => {
        const company = view?.companies.find(c => c.id === addTo);
        if (!company) return;
        const key = `${company.id} ${model}`;
        setItems(l => (l.some(i => i.key === key || (i.company.id === company.id && i.model === model)) ? l
            : [...l, { key, company, model, saved: false, use: l.filter(i => i.use).length < MAX_MODELS }]));
    };
    const use = (mode: ModelPick['mode'], i: Item) => {
        setOpen(false);
        onUse({ mode, companyId: i.company.id, model: i.model });
    };

    const answers = items.map(i => {
        const r = results[i.key];
        return r && r !== 'busy' ? r : undefined;
    });
    const differs = differing(answers.map(r => (r?.ok ? r.reading : undefined)));
    const times = answers.filter(r => r?.ok).map(r => r?.ms ?? 0);
    const fastest = !busy && times.length > 1 ? Math.min(...times) : -1;
    const addCompany = view?.companies.find(c => c.id === addTo);

    return (
        <>
            <Button variant="secondary" size="sm" onClick={() => setOpen(true)} className="gap-[6px]">
                <FlaskConical size={15} /> Test models
            </Button>
            <Dialog open={open} onOpenChange={setOpen}>
                <DialogContent aria-labelledby="llm-test-title" showCloseButton className="w-[720px]">
                    <DialogHeader className="flex-col gap-[4px] pr-[60px]">
                        <DialogTitle id="llm-test-title">Test models</DialogTitle>
                        <DialogDescription>Send one message to several models and compare time, tokens and what they read. Nothing is traded.</DialogDescription>
                    </DialogHeader>
                    <DialogBody className="gap-[14px]">
                        {!view && !error && <div className="flex items-center gap-[8px] text-sg-muted"><Spinner size={18} /> Reading from MEGA…</div>}
                        {error && <div className="text-[0.82rem] text-sg-loss break-words">{error}</div>}
                        {view?.problem && <div className="text-[0.82rem] text-sg-warn break-words">Testing is off: {view.problem}</div>}
                        {view && view.companies.length === 0 && <div className="text-[0.84rem] text-sg-muted">No company saved yet. Add one in Manage first.</div>}
                        {view && view.companies.length > 0 && (
                            <>
                                <div className="flex flex-col gap-[8px]">
                                    <div className="flex flex-wrap items-center gap-[8px]">
                                        <span className="text-[0.8rem] text-sg-muted">Message</span>
                                        {SAMPLES.map(s => (
                                            <Button key={s.name} variant="secondary" size="sm" onClick={() => { setText(s.text); setOnCall(s.onCall); change(); }}>{s.name}</Button>
                                        ))}
                                    </div>
                                    <textarea value={text} rows={3} maxLength={MAX_TEXT} aria-label="Test message" onChange={e => { setText(e.target.value); change(); }}
                                        className="w-full rounded-ctrl border border-sg-line bg-sg-bg px-[10px] py-[8px] text-[0.86rem] text-sg-text resize-y focus-visible:outline-none focus-visible:shadow-ring lte-640:text-[16px]" />
                                    <label className="flex items-center gap-[8px] text-[0.8rem] cursor-pointer">
                                        <Switch checked={onCall} onCheckedChange={v => { setOnCall(v); change(); }} aria-label="Reply to an open call" />
                                        Reply to an open call (SENSEX 85000 CE, bought at 320)
                                    </label>
                                </div>

                                <div className="flex flex-col gap-[8px]">
                                    {items.map((i, n) => {
                                        const r = results[i.key];
                                        const a = answers[n];
                                        const limits = i.saved && a?.ok ? limitsText(i.company, a.tokens ?? 0) : '';
                                        return (
                                            <div key={i.key} className="rounded-ctrl border border-sg-line p-[10px] flex flex-col gap-[6px] text-[0.82rem]">
                                                <div className="flex flex-wrap items-center gap-x-[10px] gap-y-[4px]">
                                                    <label className="flex items-center gap-[8px] min-w-0 flex-1 cursor-pointer">
                                                        <input type="checkbox" checked={i.use} disabled={busy || (!i.use && chosen.length >= MAX_MODELS)}
                                                            onChange={e => setItems(l => l.map(x => (x.key === i.key ? { ...x, use: e.target.checked } : x)))} />
                                                        <span className="font-semibold">{i.company.name}</span>
                                                        <span className="font-mono text-[0.76rem] text-sg-muted break-all">{i.model}</span>
                                                    </label>
                                                    {i.saved ? <Badge>{i.company.off ? 'Saved, off' : 'In use'}</Badge> : (
                                                        <Button variant="ghost" size="icon-32" aria-label={`Remove ${i.model}`} disabled={busy} onClick={() => setItems(l => l.filter(x => x.key !== i.key))}><X size={15} /></Button>
                                                    )}
                                                </div>
                                                {r === 'busy' && <div className="flex items-center gap-[8px] text-sg-muted"><Spinner size={14} /> Waiting for the answer…</div>}
                                                {a && !a.ok && <div className="text-sg-loss break-words">Failed: {a.error}</div>}
                                                {a?.ok && (
                                                    <>
                                                        <div className="flex flex-wrap gap-x-[14px] gap-y-[2px] tabular-nums">
                                                            <span className={cn('font-semibold', (a.ms ?? 0) > SLOW_MS ? 'text-sg-warn' : 'text-sg-profit')}>
                                                                {seconds(a.ms ?? 0)}{a.ms === fastest ? ', fastest' : ''}{(a.ms ?? 0) > SLOW_MS ? ', slow' : ''}
                                                            </span>
                                                            <span className="text-sg-muted">{tokensText(a)}</span>
                                                            {limits && <span className="text-sg-muted">your limits: about {limits}</span>}
                                                        </div>
                                                        {a.note && <div className="text-sg-warn">{a.note}</div>}
                                                        {a.reading && (
                                                            <div className="break-words">
                                                                {readingText(a.reading)}
                                                                {!busy && differs[n] && <span className="text-sg-warn"> · differs from the others</span>}
                                                            </div>
                                                        )}
                                                        <div className="flex flex-wrap gap-[8px]">
                                                            {i.saved && i.company !== view.companies[0] && <Button variant="secondary" size="sm" onClick={() => use('first', i)}>Use this model first</Button>}
                                                            {!i.saved && (
                                                                <>
                                                                    <Button variant="secondary" size="sm" onClick={() => use('add', i)}>Use this model: add it</Button>
                                                                    <Button variant="secondary" size="sm" onClick={() => use('replace', i)}>Replace {i.company.model}</Button>
                                                                </>
                                                            )}
                                                        </div>
                                                    </>
                                                )}
                                            </div>
                                        );
                                    })}
                                </div>

                                {items.length < 2 * MAX_MODELS && (
                                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-[10px] items-start text-[0.74rem] text-sg-muted">
                                        <label className="flex flex-col gap-[4px]">Add a model to test, from
                                            <NativeSelect variant="form" value={addTo} onChange={e => setAddTo(e.target.value)} aria-label="Company">
                                                {view.companies.map(c => <option key={c.id} value={c.id}>{c.name}</option>)}
                                            </NativeSelect>
                                        </label>
                                        {addCompany && (
                                            <div className="flex flex-col gap-[4px]">Model
                                                <ModelPicker key={addTo} value="" company={addCompany} lists={lists.current} disabled={!view.editable || busy} onChange={addModel} />
                                            </div>
                                        )}
                                    </div>
                                )}
                                <p className="text-[0.74rem] text-sg-faint m-0">
                                    Uses one request of each ticked model, two if its first answer is not usable. Over {seconds(SLOW_MS)} is slow: trade messages go to faster models first.
                                </p>
                            </>
                        )}
                    </DialogBody>
                    <DialogFooter className="justify-end gap-[10px]">
                        <Button variant="default" size="md" disabled={busy || !view?.editable || chosen.length === 0 || !text.trim()} onClick={send}>
                            {busy ? 'Testing…' : `Send test to ${chosen.length} model${chosen.length === 1 ? '' : 's'}`}
                        </Button>
                    </DialogFooter>
                </DialogContent>
            </Dialog>
        </>
    );
}
