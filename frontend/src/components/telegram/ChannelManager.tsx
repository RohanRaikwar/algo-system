import { useEffect, useMemo, useState } from 'react';
import { Lock, Plus, Search, Settings2, Trash2 } from 'lucide-react';
import {
    fetchTelegramChannels,
    saveTelegramChannels,
    type TelegramChannel,
    type TelegramChannelsView,
} from '../../services/api';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Dialog, DialogBody, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Spinner } from '@/components/ui/spinner';
import { Switch } from '@/components/ui/switch';
import { NeedLevels } from './NeedLevels';
import { GroupAvatar } from './GroupList';


/** Default strategy name for a channel title, as the backend makes it (model.TGStrategyNameFor). */
export function strategyNameFor(title: string, chatId: number): string {
    const name = title.toUpperCase().replace(/[^A-Z0-9]+/g, '_').replace(/^_+|_+$/g, '').slice(0, 40).replace(/_+$/, '');
    return name ? `TG_${name}` : `TG_${chatId}`;
}

/** Max per-channel entry cap, ₹50 (model.MaxTGChannelEntryCapPaise). */
export const MAX_ENTRY_CAP_PAISE = 5000;

/** Paise from the entry-cap input (rupees, blank = index default); null when invalid. */
export function capPaiseOf(input: string): number | null {
    const v = input.trim();
    if (v === '') return 0;
    if (!/^\d+(\.\d{1,2})?$/.test(v)) return null;
    const [whole, frac = ''] = v.split('.');
    const p = Number(whole) * 100 + Number((frac + '00').slice(0, 2));
    return p <= MAX_ENTRY_CAP_PAISE ? p : null;
}

/** The entry-cap input text for a stored cap (blank = index default). */
export function capInputOf(paise?: number): string {
    if (!paise) return '';
    return paise % 100 === 0 ? String(paise / 100) : (paise / 100).toFixed(2);
}

function CapInput({ paise, onChange }: { paise?: number; onChange: (p: number) => void }) {
    const [text, setText] = useState(capInputOf(paise));
    const bad = capPaiseOf(text) === null;
    return (
        <Input
            value={text}
            inputMode="decimal"
            placeholder="index default"
            onChange={e => {
                setText(e.target.value);
                const p = capPaiseOf(e.target.value);
                if (p !== null) onChange(p);
            }}
            className={cn('w-[110px] h-[30px] tabular-nums text-[0.8rem]', bad && 'border-sg-loss')}
            aria-label="Entry cap in rupees"
            aria-invalid={bad}
        />
    );
}

/**
 * "Manage channels": the followed Telegram channels, edited on the
 * dashboard instead of TG_CHAT_IDS. Changes apply at once in tgsignal and
 * stratengine (no restart). Saving uses the dashboard login session.
 */
export function ChannelManager({ onSaved }: { onSaved?: () => void }) {
    const [open, setOpen] = useState(false);
    const [view, setView] = useState<TelegramChannelsView | null>(null);
    const [list, setList] = useState<TelegramChannel[]>([]);
    const [loading, setLoading] = useState(false);
    const [query, setQuery] = useState('');
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState('');
    const [done, setDone] = useState('');

    useEffect(() => {
        if (!open) return;
        let alive = true;
        setLoading(true);
        setError('');
        setDone('');
        fetchTelegramChannels().then(v => {
            if (!alive) return;
            setLoading(false);
            if (!v) {
                setError('Could not load the channel list from the gateway.');
                return;
            }
            setView(v);
            setList(v.channels);
        });
        return () => {
            alive = false;
        };
    }, [open]);

    const followed = useMemo(() => new Set(list.map(c => c.chat_id)), [list]);
    const titleOf = (id: number) => view?.dialogs.find(d => d.chat_id === id)?.title;
    const candidates = useMemo(() => {
        const q = query.trim().toLowerCase();
        return (view?.dialogs ?? []).filter(d => !followed.has(d.chat_id) && (!q || d.title.toLowerCase().includes(q) || String(d.chat_id).includes(q)));
    }, [view, followed, query]);

    const update = (id: number, patch: Partial<TelegramChannel>) =>
        setList(l => l.map(c => (c.chat_id === id ? { ...c, ...patch } : c)));
    const add = (id: number, title: string) =>
        setList(l => [...l, { chat_id: id, title, strategy: strategyNameFor(title, id), wait_active: true }]);
    const remove = (id: number) => setList(l => l.filter(c => c.chat_id !== id));

    const dirty = JSON.stringify(list) !== JSON.stringify(view?.channels ?? []);

    const save = async () => {
        setBusy(true);
        setError('');
        setDone('');
        try {
            const saved = await saveTelegramChannels(list);
            setList(saved);
            setView(v => (v ? { ...v, channels: saved } : v));
            setDone('Saved. tgsignal and stratengine follow the new list now.');
            onSaved?.();
        } catch (e) {
            setError(e instanceof Error ? e.message : String(e));
        } finally {
            setBusy(false);
        }
    };

    return (
        <>
            <Button variant="secondary" size="sm" onClick={() => setOpen(true)} className="gap-[6px]">
                <Settings2 size={15} /> Manage
            </Button>
            <Dialog open={open} onOpenChange={setOpen}>
                <DialogContent aria-labelledby="tg-channels-title" showCloseButton className="w-[620px]">
                    <DialogHeader>
                        <DialogTitle id="tg-channels-title">Telegram channels</DialogTitle>
                        <DialogDescription>Channels whose calls we read and trade. Changes apply at once, no restart.</DialogDescription>
                    </DialogHeader>
                    <DialogBody className="gap-[14px]">
                        {loading ? (
                            <div className="flex items-center gap-[8px] text-sg-muted"><Spinner size={18} /> Loading…</div>
                        ) : (
                            <>
                                <section className="flex flex-col gap-[8px]">
                                    <div className="text-[0.72rem] font-semibold uppercase tracking-[0.04em] text-sg-faint">Following ({list.length})</div>
                                    {list.length === 0 && <div className="text-[0.84rem] text-sg-muted">No channel followed. Add one below.</div>}
                                    {list.map(c => {
                                        const title = c.title || titleOf(c.chat_id) || `Chat ${c.chat_id}`;
                                        return (
                                            <div key={c.chat_id} className={cn('rounded-ctrl border border-sg-line p-[10px] flex flex-col gap-[8px]', c.paused && 'opacity-70')}>
                                                <div className="flex items-center gap-[10px]">
                                                    <GroupAvatar id={c.chat_id} title={title} size={34} />
                                                    <div className="min-w-0 flex-1">
                                                        <div className="font-semibold truncate">{title}</div>
                                                        <div className="text-[0.72rem] text-sg-faint tabular-nums">{c.chat_id}</div>
                                                    </div>
                                                    {c.paused && <Badge tone="warn">Paused</Badge>}
                                                    <Button variant="ghost" size="icon-32" aria-label={`Remove ${title}`} onClick={() => remove(c.chat_id)}>
                                                        <Trash2 size={16} />
                                                    </Button>
                                                </div>
                                                <label className="flex items-center gap-[8px] text-[0.8rem] text-sg-muted">
                                                    <span className="w-[86px] shrink-0">Strategy</span>
                                                    <Input
                                                        value={c.strategy}
                                                        onChange={e => update(c.chat_id, { strategy: e.target.value.toUpperCase().replace(/[^A-Z0-9_]/g, '_') })}
                                                        className="font-mono text-[0.8rem] h-[30px]"
                                                        aria-label="Strategy name"
                                                    />
                                                </label>
                                                <div className="flex items-center gap-[16px] flex-wrap text-[0.8rem] text-sg-muted">
                                                    <label className="flex items-center gap-[8px] cursor-pointer">
                                                        <Switch
                                                            checked={!!c.buy_on_price}
                                                            onCheckedChange={v => update(c.chat_id, v ? { buy_on_price: true, wait_active: false } : { buy_on_price: false, wait_active: true })}
                                                            aria-label="Buy on price"
                                                        />
                                                        Buy on price (no confirmation)
                                                    </label>
                                                    <label className={cn('flex items-center gap-[8px]', c.buy_on_price ? 'opacity-50' : 'cursor-pointer')}>
                                                        <Switch
                                                            checked={c.wait_active && !c.buy_on_price}
                                                            disabled={!!c.buy_on_price}
                                                            onCheckedChange={v => update(c.chat_id, { wait_active: v })}
                                                            aria-label="Wait for Active"
                                                        />
                                                        Wait for caller's Active
                                                    </label>
                                                    <label className="flex items-center gap-[8px]" title="Highest premium paid above the call's entry. Blank = per-index default.">
                                                        Entry cap ₹
                                                        <CapInput paise={c.entry_cap_paise} onChange={p => update(c.chat_id, { entry_cap_paise: p || undefined })} />
                                                    </label>
                                                    <label className="flex items-center gap-[8px] cursor-pointer" title="Stop follows the best premium at the trade's own distance.">
                                                        <Switch
                                                            checked={!c.no_trail}
                                                            onCheckedChange={v => update(c.chat_id, { no_trail: v ? undefined : true })}
                                                            aria-label="Trail stop"
                                                        />
                                                        Trail stop
                                                    </label>
                                                    <NeedLevels channel={c} onChange={patch => update(c.chat_id, patch)} />
                                                    <label className="flex items-center gap-[8px] cursor-pointer" title="Trade this channel's next-day / BTST / 'for tomorrow' calls (parked and armed at the next session open). Off: such calls are refused.">
                                                        <Switch
                                                            checked={!!c.btst}
                                                            onCheckedChange={v => update(c.chat_id, { btst: v || undefined })}
                                                            aria-label="Trade BTST calls"
                                                        />
                                                        BTST
                                                    </label>
                                                    <label className="flex items-center gap-[8px] cursor-pointer" title="ON: this channel's calls place REAL Angel orders (real money). OFF: paper only. Takes effect on Save. Also needs Settings → Real orders switched on. Switching off never strands an open real trade: its exits still go to Angel.">
                                                        <Switch
                                                            checked={!!c.live}
                                                            onCheckedChange={v => {
                                                                if (v && !window.confirm(`Turn REAL orders on for "${c.title || c.strategy}"? Its Telegram calls will spend real money once you Save.`)) return;
                                                                update(c.chat_id, { live: v || undefined });
                                                            }}
                                                            aria-label="Real orders"
                                                        />
                                                        <span className={c.live ? 'text-sg-loss font-semibold' : ''}>Real orders{c.live ? ' (live)' : ''}</span>
                                                    </label>
                                                    <label className="flex items-center gap-[8px] cursor-pointer">
                                                        <Switch checked={!!c.paused} onCheckedChange={v => update(c.chat_id, { paused: v })} aria-label="Pause" />
                                                        Paused
                                                    </label>
                                                </div>
                                            </div>
                                        );
                                    })}
                                </section>

                                <section className="flex flex-col gap-[8px]">
                                    <div className="text-[0.72rem] font-semibold uppercase tracking-[0.04em] text-sg-faint">Add from your Telegram</div>
                                    <div className="relative">
                                        <Search size={15} className="absolute left-[10px] top-1/2 -translate-y-1/2 text-sg-faint" />
                                        <Input value={query} onChange={e => setQuery(e.target.value)} placeholder="Search joined channels" className="pl-[32px] h-[32px]" />
                                    </div>
                                    {view && view.dialogs.length === 0 && (
                                        <div className="text-[0.8rem] text-sg-muted">No joined channels listed yet: tgsignal lists them after it logs in.</div>
                                    )}
                                    <div className="flex flex-col max-h-[220px] overflow-y-auto rounded-ctrl border border-sg-line-soft">
                                        {candidates.map(d => (
                                            <button
                                                key={d.chat_id}
                                                type="button"
                                                onClick={() => add(d.chat_id, d.title)}
                                                className="flex items-center gap-[10px] px-[10px] py-[8px] text-left hover:bg-sg-hover border-b border-sg-line-soft last:border-b-0"
                                            >
                                                <GroupAvatar id={d.chat_id} title={d.title} size={28} />
                                                <span className="min-w-0 flex-1 truncate text-[0.86rem]">{d.title}</span>
                                                <span className="text-[0.7rem] text-sg-faint">{d.channel ? 'channel' : 'group'}</span>
                                                <Plus size={16} className="text-sg-accent" />
                                            </button>
                                        ))}
                                    </div>
                                </section>

                                <p className="text-[0.74rem] text-sg-faint m-0">
                                    Removing a channel stops reading it. An open trade from it keeps its stop, but gets no more caller follow-ups.
                                    Trades stay paper unless the channel has Real orders (Live) switched on here and Settings → Real orders is on.
                                </p>
                            </>
                        )}
                        {error && <div className="text-[0.82rem] text-sg-loss break-words">{error}</div>}
                        {done && <div className="text-[0.82rem] text-sg-profit">{done}</div>}
                    </DialogBody>
                    <DialogFooter className="justify-between gap-[10px] flex-wrap">
                        {view?.editable === false ? (
                            <span className="text-[0.78rem] text-sg-warn">Editing is off: set TG_ADMIN_PIN on the gateway.</span>
                        ) : (
                            <span className="flex items-center gap-[6px] text-[0.8rem] text-sg-muted">
                                <Lock size={14} /> Signed in
                            </span>
                        )}
                        <Button variant="default" size="md" disabled={busy || !dirty || view?.editable === false} onClick={save}>
                            {busy ? 'Saving…' : 'Save'}
                        </Button>
                    </DialogFooter>
                </DialogContent>
            </Dialog>
        </>
    );
}
