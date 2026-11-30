import { Fragment, useEffect, useMemo, useRef, useState } from 'react';
import { Bot, ChevronDown } from 'lucide-react';
import type { TelegramMessage } from '../../services/api';
import { cn } from '@/lib/utils';
import { Badge, type BadgeTone } from '@/components/ui/badge';
import { arrivedAt, chatHue, llmStatus } from './groups';
import { describe, hint, stepName } from './humanize';
import { QUIET, TONE_DOT, VERDICT, dayLabel, has, msgKey, time } from './shared';
import { clock, eventTone, istDay, span, timelineParts, tradeEvents, versionStages, type EventTone, type TradeEvent } from './timeline';

/** Event tone → badge tone. */
export const TONE_BADGE: Record<EventTone, BadgeTone> = {
    profit: 'profit',
    loss: 'loss',
    warn: 'warn',
    accent: 'accent',
    muted: 'muted',
};

/** Trade events as a table in plain words: time (IST, ms), step, what happened, time since the message. */
export function EventList({ events, steps = [], className }: { events: TradeEvent[]; steps?: string[]; className?: string }) {
    return (
        <div className={cn('mt-[4px] rounded-[8px] bg-sg-bg/60 border border-sg-line-soft overflow-hidden', className)}>
            {events.length === 0 ? (
                <div className="px-[10px] py-[6px] text-[0.74rem] text-sg-faint">No events yet.</div>
            ) : (
                <table className="w-full border-collapse text-[0.78rem]">
                    <thead className="lte-900:hidden">
                        <tr className="text-left text-[0.68rem] uppercase tracking-[0.04em] text-sg-faint">
                            <th className="font-semibold px-[10px] py-[5px] whitespace-nowrap">Time</th>
                            <th className="font-semibold px-[6px] py-[5px] whitespace-nowrap">Step</th>
                            <th className="font-semibold px-[6px] py-[5px]">What happened</th>
                            <th className="font-semibold px-[10px] py-[5px] text-right whitespace-nowrap" title="Time since the message was received">After message</th>
                        </tr>
                    </thead>
                    <tbody>
                        {events.map((e, i) => (
                            <tr key={i} className="border-t border-sg-line-soft align-top lte-900:grid lte-900:grid-cols-[auto_1fr_auto] lte-900:gap-x-[8px] lte-900:px-[10px] lte-900:py-[6px]">
                                <td className="px-[10px] py-[5px] tabular-nums font-mono text-sg-muted whitespace-nowrap lte-900:p-0">
                                    <span className={cn('inline-block size-[7px] rounded-full mr-[6px] align-middle', TONE_DOT[eventTone(e.event)])} />
                                    {e.time || '—'}
                                </td>
                                <td className="px-[6px] py-[5px] font-semibold whitespace-nowrap lte-900:p-0" title={e.event}>{stepName(e.event)}</td>
                                <td className="px-[6px] py-[5px] text-sg-text break-words lte-900:p-0 lte-900:col-span-3 lte-900:row-start-2 lte-900:pl-[13px] lte-900:text-sg-muted" title={[hint(e.event), e.detail].filter(Boolean).join('\n\n')}>
                                    {describe(e.event, e.detail) || '—'}
                                </td>
                                <td className="px-[10px] py-[5px] text-right tabular-nums text-sg-faint whitespace-nowrap lte-900:p-0">
                                    {e.ms > 0 ? `+${span(e.ms)}` : ''}
                                </td>
                            </tr>
                        ))}
                    </tbody>
                </table>
            )}
            {steps.length > 0 && (
                <div className="border-t border-sg-line-soft px-[10px] py-[5px] text-[0.7rem] text-sg-faint tabular-nums" title="recv: Telegram to us · read: pattern + LLM read · then each step, time since the message arrived">
                    Speed: {steps.join(' · ')}
                </div>
            )}
        </div>
    );
}

interface BubbleProps {
    m: TelegramMessage;
    chatName: string;
    /** This version's window for the call's shared events, ms. */
    from?: number;
    until?: number;
    replyText?: string;
    phone?: boolean;
    /** Leave out the events box (the trade card shows them once). */
    hideEvents?: boolean;
    /** No group icon or name (inside a group screen). */
    bare?: boolean;
}

export function MessageBubble({ m, chatName, from, until, replyText, phone, hideEvents, bare }: BubbleProps) {
    const v = VERDICT[m.verdict] ?? { tone: 'muted' as BadgeTone, label: m.verdict };
    const steps = hideEvents ? [] : timelineParts(m, versionStages(m, from, until));
    const events = hideEvents ? [] : tradeEvents(m, from, until);
    const llm = llmStatus(m);
    const hue = chatHue(m.chat_id);
    const quiet = QUIET.has(m.verdict);
    return (
        <div className={cn('flex items-start gap-[8px]', phone ? 'max-w-full' : 'max-w-[min(760px,100%)]', quiet && 'opacity-60')}>
            <div
                className={cn('shrink-0 size-[32px] rounded-full grid place-items-center text-[0.72rem] font-bold text-white lte-900:hidden', bare && 'hidden')}
                style={{ background: `hsl(${hue} 55% 42%)` }}
                title={`Chat ${m.chat_id}`}
            >
                {chatName.replace(/[^A-Za-z0-9]/g, '').slice(0, 2).toUpperCase() || 'TG'}
            </div>
            <div className="min-w-0 flex-1 rounded-[12px] rounded-tl-[4px] bg-sg-surface border border-sg-line-soft px-[12px] pt-[8px] pb-[6px] flex flex-col gap-[4px] shadow-sm">
                <div className="flex items-center gap-[8px] text-[0.78rem]">
                    {!bare && <span className="font-semibold" style={{ color: `hsl(${hue} 70% 62%)` }}>{chatName}</span>}
                    <span className="text-sg-faint">#{m.msg_id}</span>
                    <span className="ml-auto flex items-center gap-[4px] flex-wrap justify-end">
                        <Badge tone={TONE_BADGE[llm.tone]} title="How the LLM read this message" className={cn('gap-[3px]', phone && 'text-[0.62rem] px-[5px]')}>
                            <Bot size={11} /> {llm.label}
                        </Badge>
                        <Badge tone={v.tone} className={cn(phone && 'text-[0.66rem] px-[6px]')}>{v.label}</Badge>
                    </span>
                </div>
                {m.reply_to ? (
                    <div className="border-l-[3px] rounded-[4px] bg-sg-raised px-[8px] py-[4px] text-[0.78rem] text-sg-muted" style={{ borderColor: `hsl(${hue} 55% 50%)` }}>
                        <div className="font-semibold text-sg-text">↩ #{m.reply_to}</div>
                        {replyText && <div className="line-clamp-2 whitespace-pre-line">{replyText}</div>}
                    </div>
                ) : null}
                <div className={cn('whitespace-pre-line break-words', phone ? 'text-[0.86rem]' : 'text-[0.88rem]')}>{m.text}</div>
                {m.english && (
                    <div className="text-[0.8rem] text-sg-muted italic">{m.english}</div>
                )}
                {m.summary && <div className="font-mono text-[0.78rem] text-sg-accent break-words">{m.summary}</div>}
                {m.reason && <div className="text-[0.74rem] text-sg-faint">{m.reason}</div>}

                {(events.length > 0 || steps.length > 0) && <EventList events={events} steps={steps} />}

                <div className="self-end flex items-center gap-[6px] text-[0.7rem] text-sg-faint tabular-nums" title={`Sent ${clock(m.sent_at)} IST${has(m.received_at) ? ` · received ${clock(m.received_at)}` : ''}`}>
                    {m.edited && <span>edited</span>}
                    <span>{time(m.sent_at)}</span>
                </div>
            </div>
        </div>
    );
}

interface ThreadProps {
    /** Messages to show, newest first (as the API sends them). */
    messages: TelegramMessage[];
    /** Every message, for edit windows and reply quotes. */
    all: TelegramMessage[];
    /** Display name of a chat. */
    nameOf: (chat: number) => string;
    /** Phone portrait: fill the screen edge to edge. */
    phone?: boolean;
    /** Height class of the scroll box (default 72vh, phone fills the screen). */
    heightClass?: string;
    bare?: boolean;
}

/** The messages as a group chat: oldest on top, day separators, follows new messages while at the bottom. */
export function ChatThread({ messages, all, nameOf, phone, heightClass, bare }: ThreadProps) {
    const boxRef = useRef<HTMLDivElement>(null);
    const atBottom = useRef(true);
    const [away, setAway] = useState(false);
    const [unseen, setUnseen] = useState(0);
    const seenCount = useRef(0);

    // Versions of the same message (edits) split the call's shared events by arrival.
    const windows = useMemo(() => {
        const byKey = new Map<string, number[]>();
        for (const m of all) {
            const list = byKey.get(msgKey(m)) ?? [];
            list.push(arrivedAt(m));
            byKey.set(msgKey(m), list);
        }
        for (const list of byKey.values()) list.sort((a, b) => a - b);
        return byKey;
    }, [all]);

    const texts = useMemo(() => {
        const t = new Map<string, string>();
        for (const m of [...all].reverse()) t.set(msgKey(m), m.text); // newest version wins
        return t;
    }, [all]);

    const ordered = useMemo(() => [...messages].reverse(), [messages]);

    useEffect(() => {
        const el = boxRef.current;
        const grew = ordered.length - seenCount.current;
        seenCount.current = ordered.length;
        if (el && atBottom.current) el.scrollTop = el.scrollHeight;
        else if (grew > 0) setUnseen(n => n + grew);
    }, [ordered]);

    const toBottom = () => {
        const el = boxRef.current;
        if (el) el.scrollTo({ top: el.scrollHeight, behavior: 'smooth' });
    };

    let lastDay = '';
    return (
        <div className={cn('relative', phone && 'mx-[-12px]')}>
            <div
                ref={boxRef}
                onScroll={e => {
                    const el = e.currentTarget;
                    const bottom = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
                    atBottom.current = bottom;
                    setAway(!bottom);
                    if (bottom) setUnseen(0);
                }}
                className={cn(
                    'overflow-y-auto overscroll-contain bg-sg-bg flex flex-col',
                    phone
                        ? 'min-h-[320px] px-[6px] py-[8px] gap-[8px] border-y border-sg-line-soft'
                        : 'rounded-panel border border-sg-line px-[12px] py-[10px] gap-[10px] lte-900:px-[8px]',
                    heightClass ?? (phone ? 'h-[calc(100dvh-224px-env(safe-area-inset-top)-env(safe-area-inset-bottom))]' : 'max-h-[72vh]'),
                )}
            >
                {ordered.map(m => {
                    const day = istDay(m.sent_at);
                    const sep = day && day !== lastDay ? day : '';
                    lastDay = day || lastDay;
                    const versions = windows.get(msgKey(m)) ?? [];
                    const at = arrivedAt(m);
                    const idx = versions.indexOf(at);
                    const from = idx > 0 ? at : undefined;
                    const until = idx >= 0 && idx < versions.length - 1 ? versions[idx + 1] : undefined;
                    return (
                        <Fragment key={`${m.msg_id}-${m.sent_at}-${m.edited ? 'e' : ''}`}>
                            {sep && (
                                <div className="sticky top-0 z-[5] self-center text-[0.72rem] text-sg-muted bg-sg-raised/95 backdrop-blur-sm shadow-sm rounded-full px-[10px] py-[2px] my-[2px]">
                                    {dayLabel(sep)}
                                </div>
                            )}
                            <MessageBubble
                                m={m}
                                chatName={nameOf(m.chat_id)}
                                from={from}
                                until={until}
                                replyText={m.reply_to ? texts.get(`${m.chat_id}:${m.reply_to}`) : undefined}
                                phone={phone}
                                bare={bare}
                            />
                        </Fragment>
                    );
                })}
            </div>
            {away && (
                <button
                    type="button"
                    onClick={toBottom}
                    aria-label="Jump to latest message"
                    className="absolute right-[14px] bottom-[14px] z-[10] size-[40px] rounded-full grid place-items-center bg-sg-surface border border-sg-line text-sg-text shadow-lg active:scale-95 [transition:transform_0.1s]"
                >
                    <ChevronDown size={20} />
                    {unseen > 0 && (
                        <span className="absolute -top-[6px] -right-[4px] min-w-[18px] h-[18px] px-[4px] rounded-full bg-sg-accent text-white text-[0.66rem] font-bold grid place-items-center tabular-nums">
                            {unseen}
                        </span>
                    )}
                </button>
            )}
        </div>
    );
}
