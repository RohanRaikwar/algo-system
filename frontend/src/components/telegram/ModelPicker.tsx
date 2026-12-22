import { useEffect, useState } from 'react';
import { ChevronDown } from 'lucide-react';
import { fetchLLMModels, type LLMCompany } from '../../services/api';
import { cn } from '@/lib/utils';
import { Input } from '@/components/ui/input';
import { Spinner } from '@/components/ui/spinner';
import { listKey, matchModels, type ModelLists } from './llmModels';

/** Most names shown at once; typing narrows a longer list. */
const SHOWN = 200;

type Loaded = { key: string; models?: string[]; error?: string };

/**
 * The models one company offers, to choose from. The list loads by itself
 * once a key is typed; for a saved key when it is opened, so opening the
 * window alone asks no company. Nothing is chosen at first.
 */
export function ModelPicker({ value, company, lists, onChange, disabled }: {
    value: string;
    company: Pick<LLMCompany, 'id' | 'name' | 'url' | 'key' | 'key_from' | 'has_key'>;
    lists: ModelLists;
    onChange: (model: string) => void;
    disabled?: boolean;
}) {
    const [open, setOpen] = useState(false);
    const [query, setQuery] = useState('');
    const [loaded, setLoaded] = useState<Loaded>({ key: '' });
    const [again, setAgain] = useState(0);
    const key = listKey(company);
    const wanted = !disabled && key !== '' && (open || !!company.key);

    useEffect(() => {
        if (!wanted) return;
        let alive = true; // a late answer for an older key is dropped
        const t = setTimeout(() => {
            lists.load(key, () => fetchLLMModels(company))
                .then(l => alive && setLoaded({ key, models: l.models }))
                .catch(e => alive && setLoaded({ key, error: e instanceof Error ? e.message : String(e) }));
        }, company.key ? 500 : 0); // while a key is typed
        return () => {
            alive = false;
            clearTimeout(t);
        };
        // eslint-disable-next-line react-hooks/exhaustive-deps -- key stands for the company's address and key
    }, [key, wanted, again, lists]);

    const now = loaded.key === key ? loaded : undefined;
    const busy = wanted && !now;
    const matches = matchModels(now?.models ?? [], query);
    const typed = query.trim();
    const choose = (m: string) => {
        onChange(m);
        setOpen(false);
        setQuery('');
    };
    const item = 'w-full text-left px-[10px] py-[6px] font-mono text-[0.78rem] text-sg-text break-all hover:bg-sg-raised focus-visible:bg-sg-raised cursor-pointer';

    return (
        <div className="flex flex-col gap-[4px] min-w-0">
            <button type="button" disabled={disabled} aria-expanded={open} aria-label="Model" onClick={() => setOpen(o => !o)}
                className="flex items-center justify-between gap-[8px] h-[32px] px-[10px] rounded-ctrl border border-sg-line bg-sg-bg text-[0.8rem] text-left min-w-0 cursor-pointer hover:border-sg-line-hover disabled:opacity-60">
                <span className={cn('truncate', value ? 'font-mono text-sg-text' : 'text-sg-faint')}>{value || 'Choose a model'}</span>
                {busy ? <Spinner size={14} /> : <ChevronDown size={14} className="shrink-0" />}
            </button>
            {open && (
                <div className="rounded-ctrl border border-sg-line bg-sg-bg overflow-hidden">
                    <Input value={query} autoFocus onChange={e => setQuery(e.target.value)} spellCheck={false} aria-label="Search or type a model"
                        placeholder={now?.models ? `Search ${now.models.length} models` : 'Type the model name'} className="h-[32px] text-[0.8rem] rounded-none border-0 border-b border-sg-line"
                        onKeyDown={e => {
                            if (e.key !== 'Enter') return;
                            e.preventDefault();
                            if (matches.length === 1) choose(matches[0]);
                        }} />
                    <div className="max-h-[200px] overflow-y-auto">
                        {!key && <div className="px-[10px] py-[8px] text-[0.78rem]">Paste the key first, then the models load by themselves.</div>}
                        {busy && <div className="px-[10px] py-[8px] text-[0.78rem]">Loading models…</div>}
                        {matches.slice(0, SHOWN).map(m => (
                            <button key={m} type="button" onClick={() => choose(m)} className={cn(item, m === value && 'font-semibold')}>{m}</button>
                        ))}
                        {matches.length > SHOWN && <div className="px-[10px] py-[6px] text-[0.74rem] text-sg-faint">{matches.length - SHOWN} more: type to search</div>}
                        {now?.models && matches.length === 0 && !typed && <div className="px-[10px] py-[8px] text-[0.78rem]">The company lists no models: type the name.</div>}
                        {typed && !/\s/.test(typed) && !matches.includes(typed) && (
                            <button type="button" onClick={() => choose(typed)} className={cn(item, 'border-t border-sg-line')}>Use “{typed}” as typed</button>
                        )}
                    </div>
                </div>
            )}
            {open && now?.error && (
                <span className="text-[0.74rem] text-sg-loss break-words">
                    {now.error}{' '}
                    <button type="button" className="underline cursor-pointer" onClick={() => { setLoaded({ key: '' }); setAgain(n => n + 1); }}>Try again</button>
                </span>
            )}
            {value && now?.models && now.models.length > 0 && !now.models.includes(value.replace(/^models\//, '')) && (
                <span className="text-[0.74rem] text-sg-warn">This company does not list {value}.</span>
            )}
        </div>
    );
}
