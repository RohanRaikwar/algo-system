import type { LLMCompany, LLMModelList, LLMReading, LLMTrial } from '../../services/api';

/** Slower than this on average, a model gets trade messages last (backend slowMS). */
export const SLOW_MS = 1500;

export const hostOf = (url: string) => {
    try {
        return new URL(url).host.toLowerCase();
    } catch {
        return '';
    }
};

/** A name no other company has: "Gemini", "Gemini 2"… */
export function freeName(name: string, taken: string[]): string {
    const used = new Set(taken.map(t => t.trim().toLowerCase()));
    if (!used.has(name.toLowerCase())) return name;
    let n = 2;
    while (used.has(`${name} ${n}`.toLowerCase())) n++;
    return `${name} ${n}`;
}

type KeyOf = Pick<LLMCompany, 'id' | 'key' | 'key_from' | 'key_last4'>;

/** Tells keys apart by their last characters; '' = no key known. */
export function keyTag(c: KeyOf, all: KeyOf[]): string {
    if (c.key) return c.key.slice(-4);
    if (c.key_last4) return c.key_last4;
    const from = c.key_from ? all.find(o => o.id === c.key_from) : undefined;
    return from ? from.key?.slice(-4) || from.key_last4 || '' : '';
}

type ListOf = Pick<LLMCompany, 'id' | 'url' | 'key' | 'key_from' | 'has_key'>;

/** Names the address and key a model list belongs to; '' while one is missing. */
export function listKey(c: ListOf): string {
    const key = c.key ? `key:${c.key}` : c.has_key ? `saved:${c.id}` : c.key_from ? `saved:${c.key_from}` : '';
    return key && hostOf(c.url) ? `${c.url.trim()} ${key}` : '';
}

/** Model lists already asked for, one request per address and key. A failed one can be asked again. */
export class ModelLists {
    private lists = new Map<string, Promise<LLMModelList>>();
    load(key: string, ask: () => Promise<LLMModelList>): Promise<LLMModelList> {
        const have = this.lists.get(key);
        if (have) return have;
        const p = ask();
        this.lists.set(key, p);
        p.catch(() => this.lists.delete(key));
        return p;
    }
    /** The next load asks again. */
    forget(key: string) {
        this.lists.delete(key);
    }
}

/** Models matching every word typed. */
export function matchModels(models: string[], query: string): string[] {
    const words = query.toLowerCase().split(/\s+/).filter(Boolean);
    return models.filter(m => words.every(w => m.toLowerCase().includes(w)));
}

/** A model chosen in Test models: replace the company's model, add it as a row, or move the row to the top. */
export interface ModelPick {
    mode: 'replace' | 'add' | 'first';
    companyId: string;
    model: string;
}

/** The companies with p applied, or why it cannot be. Nothing is saved. */
export function applyPick(companies: LLMCompany[], p: ModelPick, max: number): LLMCompany[] | string {
    const c = companies.find(x => x.id === p.companyId);
    if (!c) return 'This company was removed meanwhile.';
    switch (p.mode) {
        case 'first':
            return [c, ...companies.filter(x => x !== c)];
        case 'replace':
            return companies.map(x => (x === c ? { ...x, model: p.model, reasoning: '' } : x));
        case 'add':
            if (companies.length >= max) return `At most ${max} companies: remove one first.`;
            return [...companies, { id: '', name: freeName(c.name, companies.map(x => x.name)), url: c.url, model: p.model, key_from: c.id }];
    }
}

type Limits = Pick<LLMCompany, 'rpm' | 'tpm' | 'rpd' | 'tpd'>;

/** Messages of this size a limit allows: requests, or tokens / size, whichever is smaller; undefined = no limit set. */
export function messagesFor(reqs: number | undefined, tokens: number | undefined, size: number): number | undefined {
    const each = [reqs, tokens && size > 0 ? Math.floor(tokens / size) : undefined].filter((n): n is number => !!n || n === 0);
    return each.length ? Math.min(...each) : undefined;
}

export function limitsText(l: Limits, size: number): string {
    const day = messagesFor(l.rpd, l.tpd, size);
    const minute = messagesFor(l.rpm, l.tpm, size);
    const n = (v: number) => v.toLocaleString('en-IN');
    return [day !== undefined && `${n(day)} a day`, minute !== undefined && `${n(minute)} a minute`].filter(Boolean).join(', ');
}

/** What a model read, in one line. */
export function readingText(r: LLMReading): string {
    const list = (r.targets ?? []).filter(Boolean).join(', ');
    switch (r.kind) {
        case 'new_call':
            return ['New call: ' + [r.underlying, r.strike || '', r.option_type].filter(Boolean).join(' '),
                r.trigger && `entry ${r.trigger}`, r.sl && `SL ${r.sl}`, list && `targets ${list}`, r.timing === 'tomorrow' && 'for tomorrow'].filter(Boolean).join(', ');
        case 'follow_up':
            return ['Follow-up: ' + (r.action || 'none').replace(/_/g, ' '), r.new_sl && `SL ${r.new_sl}`, list && `targets ${list}`].filter(Boolean).join(', ');
    }
    return 'Not about a trade';
}

const num = (s: string) => /\d+(?:\.\d+)?/.exec((s ?? '').replace(/,/g, ''))?.[0].replace(/\.0+$/, '') ?? '';

/** The parts of a reading that would change a trade. */
export function signature(r: LLMReading): string {
    const targets = (r.targets ?? []).map(num).filter(Boolean).join('/');
    switch (r.kind) {
        case 'new_call':
            return [r.kind, r.underlying.toUpperCase().replace(/\s/g, ''), r.strike, r.option_type.toUpperCase(), num(r.trigger), num(r.sl), targets, r.timing === 'tomorrow'].join('|');
        case 'follow_up':
            return [r.kind, r.action, num(r.new_sl), targets].join('|');
    }
    return 'noise';
}

/** Which answers differ from what more than half of the models read; all of them when no reading has a majority. */
export function differing(readings: (LLMReading | undefined)[]): boolean[] {
    const sigs = readings.map(r => (r ? signature(r) : ''));
    const known = sigs.filter(Boolean);
    const count = (s: string) => known.filter(k => k === s).length;
    const main = known.find(s => count(s) * 2 > known.length);
    return sigs.map(s => !!s && s !== main && known.length > 1);
}

export const seconds = (ms: number) => `${(ms / 1000).toFixed(1)} s`;

export function tokensText(t: LLMTrial): string {
    const n = (v = 0) => v.toLocaleString('en-IN');
    return t.tokens ? `${n(t.tokens)} tokens (${n(t.tokens_in)} in, ${n(t.tokens_out)} out)` : 'tokens not reported';
}

/** A good test read in one line, for a row of Manage. */
export function trialText(t: LLMTrial, l: Limits): string {
    const limits = limitsText(l, t.tokens ?? 0);
    return [seconds(t.ms ?? 0) + ((t.ms ?? 0) > SLOW_MS ? ' (slow: trade messages go to faster ones first)' : ''), tokensText(t),
        t.reading && readingText(t.reading), limits && `your limits: about ${limits}`].filter(Boolean).join(' · ');
}
