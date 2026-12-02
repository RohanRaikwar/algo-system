import { ChevronRight, Users } from 'lucide-react';
import { cn } from '@/lib/utils';
import { Empty } from '@/components/ui/empty';
import { chatHue, type Group } from './groups';
import { time } from './shared';

/** Two letters for a group's round icon. */
export function initials(title: string): string {
    // NFKC turns styled letters ("𝗦𝗧𝗢𝗖𝗞") into plain ones; Array.from
    // splits by character, never inside one.
    const words = title.normalize('NFKC').replace(/[^\p{L}\p{N} ]/gu, ' ').trim().split(/\s+/).filter(Boolean);
    if (words.length === 0) return 'TG';
    const chars = words.map(w => Array.from(w));
    if (chars.length === 1) return chars[0].slice(0, 2).join('').toUpperCase();
    return (chars[0][0] + chars[1][0]).toUpperCase();
}

export function GroupAvatar({ id, title, size = 44 }: { id: number; title: string; size?: number }) {
    return (
        <div
            className="shrink-0 rounded-full grid place-items-center font-bold text-white"
            style={{ background: `hsl(${chatHue(id)} 55% 42%)`, width: size, height: size, fontSize: size * 0.36 }}
            title={`Chat ${id}`}
        >
            {initials(title)}
        </div>
    );
}

interface Props {
    groups: Group[];
    selected?: number;
    onOpen: (id: number) => void;
}

/** The followed groups, like a messaging app's chat list. */
export function GroupList({ groups, selected, onOpen }: Props) {
    if (groups.length === 0) {
        return (
            <Empty>
                <Users size={40} strokeWidth={1.5} />
                <p>No groups followed. Add one with Manage.</p>
            </Empty>
        );
    }
    return (
        <div className="flex flex-col rounded-panel border border-sg-line bg-sg-surface overflow-hidden" role="list">
            {groups.map(g => {
                const preview = g.last ? (g.last.english || g.last.text).replace(/\s+/g, ' ') : 'No messages yet';
                return (
                    <button
                        key={g.id}
                        type="button"
                        role="listitem"
                        onClick={() => onOpen(g.id)}
                        aria-current={selected === g.id ? 'true' : undefined}
                        className={cn(
                            'flex items-center gap-[12px] px-[12px] py-[10px] text-left border-b border-sg-line-soft last:border-b-0',
                            'hover:bg-sg-hover active:bg-sg-hover [-webkit-tap-highlight-color:transparent]',
                            selected === g.id && 'bg-sg-raised',
                        )}
                    >
                        <GroupAvatar id={g.id} title={g.title} />
                        <div className="min-w-0 flex-1 flex flex-col gap-[2px]">
                            <div className="flex items-baseline gap-[8px]">
                                <span className="font-semibold truncate">{g.title}</span>
                                <span className="ml-auto shrink-0 text-[0.72rem] text-sg-faint tabular-nums">{g.last ? time(g.last.sent_at) : ''}</span>
                            </div>
                            <div className="text-[0.8rem] text-sg-muted truncate">{preview}</div>
                            <div className="flex items-center gap-[8px] text-[0.72rem] text-sg-faint">
                                <span>{g.tradesToday} {g.tradesToday === 1 ? 'trade' : 'trades'} today{g.trades > g.tradesToday ? ` · ${g.trades} in 7 days` : ''}</span>
                                {g.openTrades > 0 && (
                                    <span className="inline-flex items-center gap-[4px] text-sg-profit font-semibold">
                                        <span className="size-[7px] rounded-full bg-sg-profit" /> {g.openTrades} open
                                    </span>
                                )}
                            </div>
                        </div>
                        <ChevronRight size={18} className="shrink-0 text-sg-faint" />
                    </button>
                );
            })}
        </div>
    );
}
