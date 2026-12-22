import { useEffect, useMemo, useState } from 'react';
import { useNavigate, useParams } from 'react-router-dom';
import { Bot, ChevronDown, MessageSquare, RefreshCw, Send, XCircle } from 'lucide-react';
import { fetchTelegram, fetchTelegramChat, type TelegramMessage, type TelegramView } from '../../services/api';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Card } from '@/components/ui/card';
import { Empty } from '@/components/ui/empty';
import { Spinner } from '@/components/ui/spinner';
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible';
import { PHONE_PORTRAIT_QUERY, useMediaQuery } from '../../hooks/useMediaQuery';
import { errorText, footerNote, summaryGrid } from '../signals/classes';
import { ChannelManager } from './ChannelManager';
import { GroupList } from './GroupList';
import { LLMManager } from './LLMManager';
import { LLMTest } from './LLMTest';
import type { ModelPick } from './llmModels';
import { GroupScreen } from './GroupScreen';
import { buildGroups, buildTrades } from './groups';
import { Field, StatePill, VERDICT, ago, has, kTokens, learnText, queueSize, queueText, time } from './shared';

const POLL_MS = 10_000;

/**
 * Telegram tab: the followed groups like a messaging app's chat list. A
 * group opens its trades (/telegram/:chatId), each with its call, linked
 * context messages, LLM reading and events.
 */
export function TelegramPanel() {
    const [view, setView] = useState<TelegramView | null>(null);
    const [loading, setLoading] = useState(true);
    const [failed, setFailed] = useState(false);
    const [statusOpen, setStatusOpen] = useState(false);
    const isPhone = useMediaQuery(PHONE_PORTRAIT_QUERY);
    const navigate = useNavigate();
    const { chatId } = useParams();
    const selected = chatId ? Number(chatId) : undefined;

    const [tick, setTick] = useState(0);
    const [pick, setPick] = useState<ModelPick | null>(null); // a model chosen in Test models, for Manage
    const reload = () => setTimeout(() => setTick(t => t + 1), 1500); // tgsignal applies, then its status shows the new list

    useEffect(() => {
        let alive = true;
        const load = async () => {
            const v = await fetchTelegram();
            if (!alive) return;
            setFailed(v === null);
            if (v) setView(v);
            setLoading(false);
        };
        load();
        const id = setInterval(load, POLL_MS);
        return () => {
            alive = false;
            clearInterval(id);
        };
    }, [tick]);

    // The open group's history (7 days), loaded with it and refreshed
    // like the rest; until it arrives the recent list stands in.
    const [history, setHistory] = useState<{ chat: number; messages: TelegramMessage[] } | null>(null);
    useEffect(() => {
        if (selected === undefined) return;
        let alive = true;
        const load = async () => {
            const v = await fetchTelegramChat(selected);
            if (alive && v) setHistory({ chat: selected, messages: v.messages });
        };
        load();
        const id = setInterval(load, POLL_MS);
        return () => {
            alive = false;
            clearInterval(id);
        };
    }, [selected, tick]);

    const all = useMemo(() => view?.messages ?? [], [view]);
    const chats = useMemo(() => view?.status?.telegram.chats ?? [], [view]);
    const titles = view?.status?.telegram.chat_titles;
    const summaries = view?.groups;
    const groups = useMemo(() => buildGroups(all, chats, titles, Date.now(), summaries), [all, chats, titles, summaries]);
    const group = selected !== undefined ? groups.find(g => g.id === selected) : undefined;
    const groupMsgs = useMemo(() => {
        if (selected === undefined) return [];
        if (history?.chat === selected) return history.messages;
        return all.filter(m => m.chat_id === selected);
    }, [all, selected, history]);
    const trades = useMemo(() => (selected === undefined ? [] : buildTrades(groupMsgs, selected)), [groupMsgs, selected]);

    if (loading) {
        return (
            <Empty>
                <Spinner size={48} strokeWidth={1.5} />
                <p>Loading Telegram status…</p>
            </Empty>
        );
    }
    if (failed && !view) {
        return (
            <Empty>
                <XCircle size={48} strokeWidth={1.5} />
                <p className={errorText}>Could not reach the API gateway. Retrying every 10 seconds.</p>
            </Empty>
        );
    }

    const st = view?.status;
    const tg = st?.telegram;
    const llm = st?.llm;
    const running = !!view?.running;

    const tgOk = running && !!tg?.connected;
    const llmOk = !!llm?.ok || !has(llm?.last_read_at);
    const waiting = queueSize(llm?.queue);

    const statusCards = (
        <>
            <div className="grid grid-cols-[repeat(2,minmax(0,1fr))] gap-[12px] lte-900:grid-cols-[minmax(0,1fr)]">
                {/* Telegram session */}
                <Card className="p-[14px] flex flex-col gap-[10px]">
                    <div className="flex items-center justify-between gap-[10px]">
                        <div className="flex items-center gap-[8px] font-semibold"><Send size={18} className="text-sg-muted" /> Telegram session</div>
                        <StatePill ok={running && !!tg?.connected} okText="Connected" badText={running ? 'Disconnected' : 'Not running'} />
                    </div>
                    {!running && <div className="text-sg-muted text-[0.84rem]">The tgsignal service is not running (no status in the last minute).</div>}
                    {tg?.last_error && <div className="text-sg-loss text-[0.82rem]">{tg.last_error}</div>}
                    <div className={summaryGrid}>
                        <Field label="Logged in as" value={tg?.user || '—'} />
                        <Field label="Groups followed" value={groups.length ? groups.map(g => g.title).join(', ') : '—'} />
                        <Field label="Connected since" value={time(tg?.since)} />
                        <Field label="Last message" value={ago(tg?.last_message_at)} />
                        {st?.reads && Object.keys(st.reads).length > 0 && <Field label="Read by regex today" value={groups
                            .filter(g => st.reads?.[String(g.id)])
                            .map(g => {
                                const r = st.reads![String(g.id)];
                                return `${g.title} ${Math.round((100 * r.code) / Math.max(r.code + r.llm, 1))}% (${r.code}/${r.code + r.llm})`;
                            }).join(' · ') || '—'} />}
                        {!!tg?.poll_rps && <Field label="Poll" value={`${tg.poll_rps.toFixed(1)} req/s · call ${((tg.poll_hot_ms ?? 0) / 1000).toFixed(1)}s · other ${((tg.poll_cold_ms ?? 0) / 1000).toFixed(1)}s`} />}
                        {st?.images && (st.images.ocr_today > 0 || st.images.dropped_today > 0 || st.images.queue > 0) && <Field label="Images today"
                            value={`OCR ${st.images.ocr_today}${st.images.queue ? ` · waiting ${st.images.queue}` : ''}${st.images.dropped_today ? ` · not read (queue full) ${st.images.dropped_today}` : ''}`}
                            tone={st.images.dropped_today ? 'text-sg-warn' : undefined} />}
                        {st?.learn && <Field label="Learnt phrases" value={learnText(st.learn)}
                            tone={st.learn.rejected ? 'text-sg-warn' : undefined} />}
                        {st?.outcomes && <Field label="Trade events delay" value={`last ${st.outcomes.last_lag_ms} ms · max today ${st.outcomes.max_lag_ms} ms`} />}
                        {!!st?.state_diffs && <Field label="Call state differences" value={`${st.state_diffs} today · last ${st.state_diff_last?.call}: ${st.state_diff_last?.have}, expected ${st.state_diff_last?.want}`} />}
                        {has(tg?.last_flood_at) && <Field label="Last FLOOD_WAIT" value={`${tg?.last_flood_sec ?? 0}s · ${ago(tg?.last_flood_at)}`} tone="text-sg-warn" />}
                    </div>
                </Card>

                {/* LLM reader */}
                <Card className="p-[14px] flex flex-col gap-[10px]">
                    <div className="flex items-center justify-between gap-[10px]">
                        <div className="flex items-center gap-[8px] font-semibold"><Bot size={18} className="text-sg-muted" /> LLM reader</div>
                        <div className="flex flex-wrap items-center justify-end gap-[8px]">
                            {llm?.enabled
                                ? <StatePill ok={llm.ok || !has(llm.last_read_at)} okText={has(llm.last_read_at) ? 'Working' : 'Ready'} badText="Failing" />
                                : <Badge>Off (built-in rules only)</Badge>}
                            <LLMTest onUse={setPick} />
                            <LLMManager onSaved={reload} pick={pick} onPicked={() => setPick(null)} />
                        </div>
                    </div>
                    {llm?.last_error && <div className="text-sg-loss text-[0.82rem] break-words">{llm.last_error}</div>}
                    <div className={summaryGrid}>
                        <Field label="Model" value={llm?.model || '—'} />
                        <Field label="Company" value={`${llm?.provider || '—'}${llm?.providers && llm.providers > 1 ? ` (+${llm.providers - 1} more)` : ''}`} />
                        <Field label="Reads today" value={`${llm?.reads_today ?? 0}${llm?.errors_today ? ` (${llm.errors_today} failed)` : ''}`} tone={llm?.errors_today ? 'text-sg-warn' : undefined} />
                        <Field label="Tokens today" value={`${(llm?.tokens_today ?? 0).toLocaleString('en-IN')} · avg ${llm?.avg_tokens ?? 0}`} />
                        <Field label="Last read" value={ago(llm?.last_read_at)} />
                        {llm?.service && <Field label="LLM service" value={llm.service === 'up' ? 'running' : 'down · built-in reader used'} tone={llm.service === 'up' ? undefined : 'text-sg-warn'} />}
                        <Field label="Queue" value={queueText(llm?.queue, llm?.running)} tone={queueSize(llm?.queue) > 5 ? 'text-sg-warn' : undefined} />
                        <Field label="Budget left" value={llm?.budget_tokens === undefined || llm.budget_tokens < 0 ? 'no limit' : `${llm.budget_tokens.toLocaleString('en-IN')} tokens`} />
                        {llm?.provider_in_use && llm.provider_in_use !== llm.provider && <Field label="Using" value={llm.provider_in_use} tone="text-sg-warn" />}
                    </div>
                    {llm?.health && llm.health.length > 0 && (
                        <div className="flex flex-col gap-[4px] text-[0.8rem]">
                            {llm.health.map(h => (
                                <div key={h.name} className="flex flex-wrap items-center gap-x-[10px] gap-y-[2px]">
                                    <span className={`font-medium ${h.sick ? 'text-sg-loss' : ''}`}>{h.name}{h.sick ? ' · skipped' : ''}</span>
                                    {h.down
                                        ? <span className="text-sg-loss break-words">not used: {h.down}</span>
                                        : <span className="text-sg-muted">{h.reads} reads · {h.avg_ms} ms avg</span>}
                                    {h.fails > 0 && <span className={h.bad > 0 ? 'text-sg-warn' : 'text-sg-muted'}>{h.fails} failed{h.bad > 0 ? ` (${h.bad} bad reply)` : ''}{h.last_error ? ` · last: ${h.last_error}` : ''}</span>}
                                    {!!h.hedge_wins && <span className="text-sg-muted">{h.hedge_wins} hedges won</span>}
                                    {!!h.day_limit && <span className={(h.day_tokens ?? 0) * 100 >= h.day_limit * 80 ? 'text-sg-warn' : 'text-sg-muted'}>{kTokens(h.day_tokens ?? 0)}/{kTokens(h.day_limit)} today</span>}
                                    {!!h.day_req_limit && <span className={(h.day_reqs_left ?? 0) * 2 < h.day_req_limit ? 'text-sg-warn' : 'text-sg-muted'}>{h.day_reqs_left ?? 0} of {h.day_req_limit} daily requests left</span>}
                                    {h.limited_until && <span className="text-sg-warn">resting until {new Date(h.limited_until).toLocaleTimeString('en-IN', { hour: '2-digit', minute: '2-digit', hour12: false })}</span>}
                                </div>
                            ))}
                        </div>
                    )}
                </Card>
            </div>

        </>
    );

    const verdictChips = st && Object.keys(st.verdicts).length > 0
        ? Object.entries(st.verdicts).sort((a, b) => b[1] - a[1]).map(([k, n]) => (
            <Badge key={k} tone={(VERDICT[k]?.tone ?? 'muted')} className="shrink-0">{VERDICT[k]?.label ?? k}: {n}</Badge>
        ))
        : null;

    const openGroup = (id: number) => navigate(`/telegram/${id}`);
    const back = () => navigate('/telegram');

    const screen = group ? (
        <GroupScreen key={group.id} group={group} trades={trades} messages={groupMsgs} phone={isPhone} onBack={isPhone ? back : undefined} />
    ) : selected !== undefined ? (
        <Empty>
            <MessageSquare size={36} strokeWidth={1.5} />
            <p>Group {selected} is not followed.</p>
        </Empty>
    ) : null;

    if (isPhone) {
        if (screen) return screen;
        return (
            <div className="flex flex-col gap-[8px]">
                {/* Status strip; tap for the full cards and today's counts. */}
                <Collapsible open={statusOpen} onOpenChange={setStatusOpen}>
                    <CollapsibleTrigger className="w-full flex items-center gap-[6px] h-[36px] px-[10px] rounded-ctrl bg-sg-surface border border-sg-line-soft text-[0.78rem] text-sg-muted">
                        <span className={cn('inline-flex items-center gap-[4px] font-semibold', tgOk ? 'text-sg-profit' : 'text-sg-loss')}>
                            <Send size={13} /> {tgOk ? 'Live' : running ? 'Down' : 'Off'}
                        </span>
                        <span className="text-sg-faint">·</span>
                        <span className={cn('inline-flex items-center gap-[4px] font-semibold', !llm?.enabled ? 'text-sg-muted' : llmOk ? 'text-sg-profit' : 'text-sg-loss')}>
                            <Bot size={13} /> {!llm?.enabled ? 'Regex' : llmOk ? 'LLM' : 'LLM failing'}
                        </span>
                        {waiting > 0 && <span className={cn('tabular-nums', waiting > 5 && 'text-sg-warn')}>· {waiting} queued</span>}
                        <span className="ml-auto tabular-nums text-sg-faint">{ago(st?.updated_at)}</span>
                        <ChevronDown size={16} className={cn('[transition:transform_0.15s]', statusOpen && 'rotate-180')} />
                    </CollapsibleTrigger>
                    <CollapsibleContent className="mt-[8px] flex flex-col gap-[8px]">
                        {statusCards}
                        {verdictChips && <div className="flex flex-wrap gap-[6px]">{verdictChips}</div>}
                    </CollapsibleContent>
                </Collapsible>

                <div className="flex items-center justify-between mt-[4px]">
                    <div className="flex items-center justify-between">
                        <div className="text-[0.74rem] font-semibold uppercase tracking-[0.04em] text-sg-faint">Groups</div>
                        <ChannelManager onSaved={reload} />
                    </div>
                    <ChannelManager onSaved={reload} />
                </div>
                <GroupList groups={groups} onOpen={openGroup} />
            </div>
        );
    }

    return (
        <div className="flex flex-col gap-[12px]">
            {statusCards}
            {verdictChips && <div className="flex flex-wrap gap-[6px]">{verdictChips}</div>}

            <div className="grid grid-cols-[340px_minmax(0,1fr)] gap-[12px] items-start lte-900:grid-cols-[minmax(0,1fr)]">
                <div className="flex flex-col gap-[6px] sticky top-[12px]">
                    <div className="flex items-center justify-between">
                        <div className="text-[0.74rem] font-semibold uppercase tracking-[0.04em] text-sg-faint">Groups</div>
                        <ChannelManager onSaved={reload} />
                    </div>
                    <GroupList groups={groups} selected={selected} onOpen={openGroup} />
                </div>
                <div className="min-w-0">
                    {screen ?? (
                        <Empty>
                            <MessageSquare size={40} strokeWidth={1.5} />
                            <p>Pick a group to see its trades.</p>
                        </Empty>
                    )}
                </div>
            </div>
            <div className={footerNote}><RefreshCw size={14} /> Refreshes every 10s · status {ago(st?.updated_at)}</div>
        </div>
    );
}
