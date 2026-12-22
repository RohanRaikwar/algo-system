import { useEffect, useState } from 'react';
import { fetchLLMModels, type LLMCompany, type LLMModelList } from '../../services/api';
import { cn } from '@/lib/utils';
import { Button } from '@/components/ui/button';
import { listKey, type ModelLists } from './llmModels';

type State = { key: string; list?: LLMModelList; error?: string };

/**
 * "Test key" under a company's key: does the company accept it? Checked by
 * itself after a key is typed, together with the model list (one request),
 * and on the button for a saved one. Uses no tokens.
 */
export function KeyCheck({ company, lists, disabled }: {
    company: Pick<LLMCompany, 'id' | 'name' | 'url' | 'key' | 'key_from' | 'has_key'>;
    lists: ModelLists;
    disabled?: boolean;
}) {
    const [state, setState] = useState<State>({ key: '' });
    const [pressed, setPressed] = useState({ key: '', n: 0 });
    const key = listKey(company);
    const wanted = !disabled && key !== '' && (!!company.key || pressed.key === key);

    useEffect(() => {
        if (!wanted) return;
        let alive = true; // an answer about an older key is dropped
        const t = setTimeout(() => {
            lists.load(key, () => fetchLLMModels(company))
                .then(list => alive && setState({ key, list }))
                .catch(e => alive && setState({ key, error: e instanceof Error ? e.message : String(e) }));
        }, company.key ? 500 : 0); // while a key is typed
        return () => {
            alive = false;
            clearTimeout(t);
        };
        // eslint-disable-next-line react-hooks/exhaustive-deps -- key stands for the company's address and key
    }, [key, wanted, pressed.n, lists]);

    const now = state.key === key ? state : undefined;
    const busy = wanted && !now;
    const press = () => {
        lists.forget(key);
        setState({ key: '' });
        setPressed(p => ({ key, n: p.n + 1 }));
    };

    return (
        <div className="flex flex-wrap items-center gap-x-[8px] gap-y-[4px] min-w-0">
            <Button variant="secondary" size="sm" disabled={disabled || !key || busy} onClick={press} title="Asks the company whether it accepts the key. Uses no tokens.">
                {busy ? 'Checking…' : 'Test key'}
            </Button>
            {now && (
                <span role="status" className={cn('min-w-0 break-words', now.error ? 'text-sg-loss' : now.list?.key_ok ? 'text-sg-profit' : 'text-sg-warn')}>
                    {now.error ?? (now.list?.key_ok
                        ? `Key works, ${now.list.models.length} models`
                        : 'Not proven: this company shows its models to anyone. Choose a model and press Test.')}
                </span>
            )}
        </div>
    );
}
