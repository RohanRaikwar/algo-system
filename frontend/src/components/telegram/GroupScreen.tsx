import { useMemo, useState } from 'react';
import { ArrowLeft, ChevronDown, MessageSquare, TrendingUp } from 'lucide-react';
import type { TelegramMessage } from '../../services/api';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Empty } from '@/components/ui/empty';
import { Switch } from '@/components/ui/switch';
import { ChatThread, EventList, MessageBubble, TONE_BADGE } from './chat';
import { GroupAvatar } from './GroupList';
import { arrivedAt, groupByDay, tradeTimeline, type Group, type Trade } from './groups';
import { dayLabel, time } from './shared';
import { rupees } from './humanize';
import { useOptionLTPStore } from '../../store/useOptionLTPStore';
import { timelineParts, versionStages } from './timeline';

type Filter = 'all' | 'open' | 'closed';

const FILTERS: { key: Filter; label: string }[] = [
    { key: 'all', label: 'All' },
    { key: 'open', label: 'Open' },
    { key: 'closed', label: 'Closed' },
];

function Section({ title, count, children }: { title: string; count?: number; children: React.ReactNode }) {
    return (
        <div className="flex flex-col gap-[6px]">
            <div className="text-[0.72rem] font-semibold uppercase tracking-[0.04em] text-sg-faint">
                {title}{count !== undefined ? ` (${count})` : ''}
            </div>
            {children}
        </div>
    );
}

/** The armed contract's live price (any pub:tick for its token), with entry and stop. */
function LivePrice({ t }: { t: Trade }) {
    const live = useOptionLTPStore(s => (t.token ? s.ltp[t.token] : undefined));
    if (!t.token && !t.levels) return null;
    // A finished call's contract is unsubscribed: its last price is stale.
    const ltp = t.status.open ? live : undefined;
    const entry = t.levels?.entry;
    const stop = t.levels?.stop;
    const tone = !ltp || !entry ? 'text-sg-muted' : stop && ltp <= stop ? 'text-sg-loss' : ltp >= entry ? 'text-sg-profit' : 'text-sg-text';
    return (
        <div className="flex items-center gap-[10px] flex-wrap text-[0.76rem] tabular-nums" title="Live price of the picked option (ticks stream while stratengine is subscribed to it)">
            {t.status.open && (
                <>
                    <span className="text-sg-muted">Live</span>
                    <span className={cn('font-semibold', tone)}>{ltp ? rupees(ltp) : '—'}</span>
                    {!ltp && t.token && <span className="text-sg-faint">no tick yet (not subscribed now)</span>}
                </>
            )}
            {entry !== undefined && <span className="text-sg-muted">entry {rupees(entry)}{t.levels?.entryHigh ? `–${rupees(t.levels.entryHigh)}` : ''}</span>}
            {stop !== undefined && <span className="text-sg-muted">stop {rupees(stop)}</span>}
        </div>
    );
}

function TradeCard({ t, phone, defaultOpen }: { t: Trade; phone?: boolean; defaultOpen?: boolean }) {
    const [open, setOpen] = useState(!!defaultOpen);
    const cur = t.versions[t.versions.length - 1];
    const first = t.versions[0];
    const title = cur.summary || cur.text.split('\n').find(l => l.trim()) || `#${t.msgId}`;
    const last = t.events[t.events.length - 1];
    const edits = t.versions.length - 1;
    const timeline = useMemo(() => tradeTimeline(t), [t]);
    // Latency of the first read of the call (its own window, before any edit).
    const steps = useMemo(
        () => timelineParts(first, versionStages(first, undefined, t.versions[1] ? arrivedAt(t.versions[1]) : undefined)),
        [first, t.versions],
    );

    return (
        <div className={cn('rounded-panel border bg-sg-surface overflow-hidden', t.status.open ? 'border-sg-accent/50' : 'border-sg-line')}>
            <button
                type="button"
                onClick={() => setOpen(o => !o)}
                aria-expanded={open}
                className="w-full text-left px-[12px] py-[10px] flex flex-col gap-[4px] hover:bg-sg-hover [-webkit-tap-highlight-color:transparent]"
            >
                <div className="flex items-center gap-[8px]">
                    <Badge tone={TONE_BADGE[t.status.tone]}>{t.status.label}</Badge>
                    <span className="text-[0.72rem] text-sg-faint">#{t.msgId}</span>
                    <span className="ml-auto text-[0.74rem] text-sg-faint tabular-nums">{time(first.sent_at)}</span>
                    <ChevronDown size={16} className={cn('text-sg-faint [transition:transform_0.15s]', open && 'rotate-180')} />
                </div>
                <div className="font-mono text-[0.8rem] text-sg-accent break-words">{title}</div>
                <LivePrice t={t} />
                <div className="flex items-center gap-[10px] flex-wrap text-[0.72rem] text-sg-muted">
                    {edits > 0 && <span>edited ×{edits}</span>}
                    <span>{t.context.length} context</span>
                    {last && (
                        <span className="tabular-nums">
                            last: <span className="font-semibold text-sg-text">{last.event}</span> {last.time}
                        </span>
                    )}
                </div>
            </button>

            {open && (
                <div className={cn('border-t border-sg-line-soft flex flex-col gap-[12px]', phone ? 'px-[8px] py-[10px]' : 'px-[12px] py-[12px]')}>
                    <Section title={edits > 0 ? 'Call and edits' : 'Call'}>
                        {t.versions.map(v => (
                            <MessageBubble key={`${v.sent_at}-${v.edited ? 'e' : ''}-${arrivedAt(v)}`} m={v} chatName="" bare hideEvents phone={phone} />
                        ))}
                    </Section>

                    <Section title="Context" count={t.context.length}>
                        {t.context.length === 0
                            ? <div className="text-[0.78rem] text-sg-faint">No follow-up or context message linked to this call.</div>
                            : t.context.map(c => (
                                <MessageBubble key={`${c.msg_id}-${c.sent_at}-${c.edited ? 'e' : ''}`} m={c} chatName="" bare hideEvents phone={phone} />
                            ))}
                    </Section>

                    <Section title="Events">
                        <EventList events={timeline} steps={steps} className="mt-0" />
                    </Section>
                </div>
            )}
        </div>
    );
}

interface Props {
    group: Group;
    trades: Trade[];
    /** Every message of this group, newest first. */
    messages: TelegramMessage[];
    phone?: boolean;
    onBack?: () => void;
}

/** One group: its trades, each with its context and events; other messages on request. */
export function GroupScreen({ group, trades, messages, phone, onBack }: Props) {
    const [filter, setFilter] = useState<Filter>('all');
    const [others, setOthers] = useState(false);

    const shown = trades.filter(t => filter === 'all' || (filter === 'open' ? t.status.open : !t.status.open));
    const openCount = trades.filter(t => t.status.open).length;
    const days = useMemo(() => groupByDay(shown), [shown]);

    // Messages that are not a call and not linked to one.
    const loose = useMemo(() => {
        const used = new Set<TelegramMessage>();
        for (const t of trades) for (const m of [...t.versions, ...t.context]) used.add(m);
        return messages.filter(m => !used.has(m));
    }, [messages, trades]);

    return (
        <div className="flex flex-col gap-[10px] min-w-0">
            <div className={cn('flex items-center gap-[10px]', phone && 'sticky top-[calc(48px+env(safe-area-inset-top))] z-[20] bg-sg-bg py-[6px] mx-[-12px] px-[12px] border-b border-sg-line-soft')}>
                {onBack && (
                    <button type="button" onClick={onBack} aria-label="Back to groups" className="size-[36px] -ml-[6px] rounded-full grid place-items-center hover:bg-sg-hover">
                        <ArrowLeft size={20} />
                    </button>
                )}
                <GroupAvatar id={group.id} title={group.title} size={36} />
                <div className="min-w-0 flex-1">
                    <div className="font-semibold truncate">{group.title}</div>
                    <div className="text-[0.74rem] text-sg-muted">
                        {trades.length} {trades.length === 1 ? 'trade' : 'trades'} · {openCount} open
                    </div>
                </div>
            </div>

            <div className="flex items-center gap-[6px] flex-wrap">
                {FILTERS.map(f => (
                    <button
                        key={f.key}
                        type="button"
                        onClick={() => setFilter(f.key)}
                        aria-pressed={filter === f.key}
                        className={cn(
                            'px-[12px] h-[28px] rounded-pill text-[0.78rem] border',
                            filter === f.key ? 'bg-sg-accent-soft border-sg-accent text-sg-text font-semibold' : 'border-sg-line text-sg-muted hover:bg-sg-hover',
                        )}
                    >
                        {f.label}
                    </button>
                ))}
                <label className="ml-auto flex items-center gap-[6px] text-[0.78rem] text-sg-muted cursor-pointer">
                    <Switch checked={others} onCheckedChange={setOthers} aria-label="Show other messages" />
                    Other messages ({loose.length})
                </label>
            </div>

            {shown.length === 0 ? (
                <Empty>
                    <TrendingUp size={36} strokeWidth={1.5} />
                    <p>{trades.length === 0 ? 'No calls from this group in the last 100 messages.' : 'No trades match this filter.'}</p>
                </Empty>
            ) : (
                <div className="flex flex-col gap-[14px]">
                    {days.map(d => {
                        const open = d.trades.filter(t => t.status.open).length;
                        return (
                            <Section
                                key={d.day || 'unknown'}
                                title={`${d.day ? dayLabel(d.day) : 'Unknown date'} · ${d.trades.length} ${d.trades.length === 1 ? 'trade' : 'trades'}${open ? ` · ${open} open` : ''}`}
                            >
                                <div className="flex flex-col gap-[8px]">
                                    {d.trades.map(t => (
                                        <TradeCard key={`${t.chatId}:${t.msgId}`} t={t} phone={phone} defaultOpen={t === shown[0] && t.status.open} />
                                    ))}
                                </div>
                            </Section>
                        );
                    })}
                </div>
            )}

            {others && (
                loose.length === 0 ? (
                    <Empty>
                        <MessageSquare size={32} strokeWidth={1.5} />
                        <p>No other messages.</p>
                    </Empty>
                ) : (
                    <ChatThread messages={loose} all={messages} nameOf={() => group.title} phone={phone} heightClass="max-h-[60vh]" bare />
                )
            )}
        </div>
    );
}
