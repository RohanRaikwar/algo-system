/**
 * Plain-words text for trade events. The detail strings come from
 * backend/internal/strategy/telegram_signal.go and
 * backend/internal/stratengine/tgsignal.go; prices there are paise.
 * Anything not matched is shown as sent.
 */

/** Paise → "₹105.00". */
export function rupees(paise: number | string): string {
    const n = Number(paise);
    if (!Number.isFinite(n)) return String(paise);
    return `₹${(n / 100).toLocaleString('en-IN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
}

/**
 * "NIFTY01DEC2625800PE" → "NIFTY 25800 PE (1 Dec)"; a monthly BSE symbol has
 * year and month but no day: "SENSEX26DEC81800PE" → "SENSEX 81800 PE (Dec 2026)".
 * Other symbols as they are.
 */
export function contract(sym: string): string {
    const bse = /^(SENSEX|BANKEX)(\d{2})([A-Z]{3})(\d+)(CE|PE)$/.exec(sym);
    if (bse) return `${bse[1]} ${bse[4]} ${bse[5]} (${bse[3][0]}${bse[3].slice(1).toLowerCase()} 20${bse[2]})`;
    const m = /^([A-Z]+?)(\d{2})([A-Z]{3})(\d{2})(\d+)(CE|PE)$/.exec(sym);
    if (!m) return sym;
    const month = m[3][0] + m[3].slice(1).toLowerCase();
    return `${m[1]} ${m[5]} ${m[6]} (${Number(m[2])} ${month})`;
}

/** "90m" / "1h30m0s" → "90 min" / "1 h 30 min". */
export function duration(d: string): string {
    const h = /(\d+)h/.exec(d)?.[1];
    const mi = /(\d+)m(?!s)/.exec(d)?.[1];
    const parts: string[] = [];
    if (h && Number(h)) parts.push(`${h} h`);
    if (mi && Number(mi)) parts.push(`${mi} min`);
    return parts.length ? parts.join(' ') : d;
}

function ms(n: number | string): string {
    const v = Number(n);
    return v >= 1000 ? `${(v / 1000).toFixed(2)} s` : `${v} ms`;
}

const SOURCE: Record<string, string> = {
    REGEX_FIRST: 'fast pattern read, LLM checks after',
    REGEX: 'pattern read',
    LLM: 'LLM read',
    BOTH: 'pattern and LLM agree',
};

/** Short name of each step. */
export const STEP: Record<string, string> = {
    CALL: 'Call read',
    EDIT: 'Call edited',
    ARMED: 'Watching',
    REPLACED: 'Re-armed',
    ACTIVE: 'Caller confirmed',
    CONFIRMED_IN_TRADE: 'Caller confirmed',
    AT_STOP_WAITING: 'Price at stop',
    FIRST_TICK: 'First price',
    NO_PRICE_CHECK: 'Price not checked',
    ENTERED: 'Buy signal',
    FILLED: 'Order filled',
    PARTIAL_FILLED: 'Part sold',
    PARTIAL_EXIT: 'Target 1 hit',
    LATE_FILL: 'Late fill',
    REBASED: 'Levels moved',
    TARGETS_SET: 'Targets set',
    ENTRY_MODIFIED: 'Entry modified',
    EXIT: 'Sold',
    BOOK_SKIPPED: 'No profit to book',
    SL_RAISED: 'Stop raised',
    LEVELS_SET: 'Levels set',
    LEVELS_MISSING: 'Waiting for levels',
    LEVELS_READY: 'Levels given',
    DROPPED: 'Cancelled',
    SUPERSEDED: 'Replaced',
    REFUSED: 'Refused',
    PARKED: 'Parked for next session',
    ENTRY_REFUSED: 'Not bought',
    PAST_CHECK: 'Past 10 min',
    PAST_FALLING: 'Price falling',
    EDIT_IGNORED: 'Edit ignored',
    FOLLOW_UP_IGNORED: 'Follow-up ignored',
    LATE_EXIT: 'Exit came too late',
    LATE_EXIT_SENT: 'Late exit sent',
    NOTE: 'Note',
};

export function stepName(event: string): string {
    return STEP[event] ?? event.toLowerCase().replace(/_/g, ' ');
}

/** How long the past-candle check took. */
function checkedIn(n?: string): string {
    return n === undefined ? '' : ` Checked in ${ms(n)}.`;
}

type Rule = [RegExp, (m: RegExpExecArray) => string];

const RULES: Record<string, Rule[]> = {
    ARMED: [
        // "above 17500 to 18000": a range call; the limit is its middle plus the cap.
        [/^(\S+) above (\d+)(?: to (\d+))? SL (\d+) \((\w+)\), waits (\S+) for Active$/, m =>
            `Waiting for the caller to confirm (Active) on ${contract(m[1])}: entry ${entryText(m[2], m[3])}, stop loss ${rupees(m[4])}. Waits up to ${duration(m[6])}, then drops. Read by: ${SOURCE[m[5]] ?? m[5]}.`],
        [/^(\S+) above (\d+)(?: to (\d+))? SL (\d+) \((\w+)\), waits (\S+)$/, m =>
            `Watching ${contract(m[1])}. Buy when the price goes above ${rupees(m[2])}${m[3] ? ` (at most ${rupees(m[3])})` : ''}; stop loss ${rupees(m[4])}. Waits up to ${duration(m[6])}. Read by: ${SOURCE[m[5]] ?? m[5]}.`],
        [/waits for the caller's Active until (\S+)$/, m => `Sold. Bought again only if the caller posts "Active" or a price before ${m[1]}.`],
        [/^the caller replied to the replaced call$/, () => 'The caller replied to this call, so it is active again.'],
    ],
    SUPERSEDED: [
        [/^replaced by call \S+ on the same contract (\S+)$/, m =>
            `A newer call on ${contract(m[1])} replaced this one. It is bought only if the caller replies to it with "Active" or a price.`],
        [/^(\S+) above (\d+) SL (\d+): edited, still replaced by a newer call$/, m =>
            `Caller edited it: entry ${rupees(m[2])}, stop loss ${rupees(m[3])}. Still replaced by the newer call.`],
    ],
    FIRST_TICK: [
        [/^premium=(\d+)(?: feed lag (-?\d+)ms)?$/, m =>
            `First live price after the call: ${rupees(m[1])}.${m[2] ? ` First price age ${ms(m[2])}.` : ''}`],
    ],
    DROPPED: [
        [/^premium (\d+) hit stop (\d+) before entry (\d+)$/, m =>
            `Not bought: the price fell to ${rupees(m[1])}, below the stop loss ${rupees(m[2])}, before it reached the entry ${rupees(m[3])}.`],
        [/^expired: no Active from the caller within (\S+) \(entry (\d+)\)$/, m =>
            `Dropped: the caller did not confirm (Active) within ${duration(m[1])}. Entry was ${rupees(m[2])}.`],
        [/^expired: no (stop loss and target|stop loss|target) from the caller within (\S+) \(entry (\d+)\)$/, m =>
            `Not bought: the caller did not give a ${m[1]} within ${duration(m[2])} (entry ${rupees(m[3])}).`],
        [/^expired: no entry (\d+) within (\S+)$/, m =>
            `Not bought: the price did not reach the entry ${rupees(m[1])} within ${duration(m[2])}.`],
        [/^missed: premium (\d+) more than (\d+)% above entry (\d+)( when Active)?$/, m =>
            `Not bought: the price ${rupees(m[1])} was already more than ${m[2]}% above the entry ${rupees(m[3])}${m[4] ? ' when the caller said Active' : ''}. Too late to buy.`],
        [/^premium (\d+) at stop (\d+) when Active$/, m =>
            `Not bought: the price ${rupees(m[1])} was at the stop loss ${rupees(m[2])} when the caller said Active.`],
        [/^TG CALLER (\w+) msg=(\S+)$/, m => `Not bought: the caller's message said ${m[1].toLowerCase().replace(/_/g, ' ')}.`],
    ],
    LEVELS_MISSING: [
        [/^waiting for the caller's (.+)$/, m =>
            `This call does not give a ${m[1]}. This channel needs ${m[1].includes(' and ') ? 'them' : 'it'}, so we wait for the caller to post ${m[1].includes(' and ') ? 'them' : 'it'}.`],
        [/^caller (\S+) says Active: waiting for the caller's (.+)$/, m =>
            `The caller confirmed the call, but it still has no ${m[2]}. We buy as soon as the caller posts ${m[2].includes(' and ') ? 'them' : 'it'}.`],
    ],
    LEVELS_READY: [
        [/^stop (\d+) targets \[([\d ]*)\]$/, m =>
            `The caller gave the missing levels: stop loss ${rupees(m[1])}${m[2].trim() ? `, targets ${m[2].trim().split(/\s+/).map(rupees).join(', ')}` : ''}.`],
    ],
    ENTERED: [
        [/^(\S+) premium=(\d+) sl=(\d+) target=(\d+) targets=\[([\d ]*)\] lots=(\d+)$/, m => {
            const ts = m[5].trim() ? m[5].trim().split(/\s+/).map(rupees).join(', ') : rupees(m[4]);
            return `Buy ${m[6]} lot${m[6] === '1' ? '' : 's'} of ${contract(m[1])} at ${rupees(m[2])}. Stop loss ${rupees(m[3])}, targets ${ts}.`;
        }],
    ],
    FILLED: [
        [/^(\w+) (\S+) fill=(\d+) qty=(\d+) \(signal premium (\d+)\)$/, m =>
            `${m[1] === 'paper' ? 'Paper order' : 'Real order'} filled: ${m[4]} qty of ${contract(m[2])} at ${rupees(m[3])} (signal price ${rupees(m[5])}).`],
    ],
    PARTIAL_FILLED: [
        [/^(\w+) (\S+) sold (\d+) lots \(qty (\d+)\) at (\d+), (\d+) lot\(s\) left for target (\d+)$/, m =>
            `Sold ${m[3]} lots (${m[4]} qty) at ${rupees(m[5])}. ${m[6]} lot${m[6] === '1' ? '' : 's'} kept for the target ${rupees(m[7])}.`],
    ],
    PARTIAL_EXIT: [
        [/^TG T1 premium=(\d+) t1=(\d+) entry=(\d+): sell (\d+) of (\d+) lots, rest to (\d+)$/, m =>
            `First target ${rupees(m[2])} reached (price ${rupees(m[1])}, bought at ${rupees(m[3])}). Selling ${m[4]} of ${m[5]} lots; the rest aims for ${rupees(m[6])}.`],
    ],
    EXIT: [
        [/^TG TARGET premium=(\d+) target=(\d+) entry=(\d+)$/, m =>
            `Sold at target: the price ${rupees(m[1])} reached the target ${rupees(m[2])} (bought at ${rupees(m[3])}).`],
        [/^TG SL premium=(\d+) sl=(\d+) entry=(\d+)$/, m =>
            `Stop loss hit: the price fell to ${rupees(m[1])}, at or below the stop ${rupees(m[2])} (bought at ${rupees(m[3])}).`],
        [/^TG (RAISED|MANUAL) STOP premium=(\d+) stop=(\d+) entry=(\d+) best=(\d+)$/, m =>
            `${m[1] === 'RAISED' ? 'Raised' : 'Hand-set'} stop hit: the price fell to ${rupees(m[2])}, at or below the stop ${rupees(m[3])} (bought at ${rupees(m[4])}, best ${rupees(m[5])}).`],
        [/^TG CALLER book small profit premium=(\d+) entry=(\d+) msg=(\S+)$/, m =>
            `The caller advised to book a small profit: sold at about ${rupees(m[1])} (bought at ${rupees(m[2])}).`],
        [/^TG CALLER (\w+) msg=(\S+)$/, m => `Sold because the caller's message said ${m[1].toLowerCase().replace(/_/g, ' ')}.`],
    ],
    BOOK_SKIPPED: [
        [/^premium (\d+) not above entry (\d+), stop (\d+) kept, caller (\S+)$/, m =>
            `The caller advised to book a small profit, but the price ${rupees(m[1])} is not above our buy price ${rupees(m[2])}. Trade kept, stop loss ${rupees(m[3])}.`],
        [/^not bought yet, caller (\S+)$/, () => 'The caller advised to book a small profit, but this call is not bought yet. It keeps waiting.'],
        [/^entry order not filled yet, caller (\S+)$/, () => 'The caller advised to book a small profit, but our buy order is not filled yet. It keeps waiting.'],
    ],
    ENTRY_REFUSED: [
        [/^not filled: TG TARGET premium=(\d+) target=(\d+)\b.*$/, m =>
            `Order not filled: the price ${rupees(m[1])} reached the target ${rupees(m[2])} before the buy order filled. Order withdrawn, nothing was bought.`],
        [/^not filled: (?:TG )?(.*)$/, m => `Order not filled and withdrawn, nothing was bought (${m[1]}).`],
    ],
    PAST_CHECK: [
        [/^last (\d+) candles: (rising|falling|flat) from (\d+), now (\d+)(?: \(checked in (\d+) ms\))?$/, m =>
            `Last ${m[1]} one-minute candles: ${m[2] === 'rising' ? 'going up' : m[2]} from ${rupees(m[3])} to ${rupees(m[4])}.${checkedIn(m[5])}`],
        [/^past candles not available \((.*)\): following the caller(?: \(checked in (\d+) ms\))?$/, m =>
            `Past candles not available (${m[1]}). Following the caller's signal.${checkedIn(m[2])}`],
    ],
    PAST_FALLING: [
        [/^last (\d+) candles: falling from (\d+), now (\d+)(?: \(checked in (\d+) ms\))?$/, m =>
            `Warning: the last ${m[1]} one-minute candles are falling, from ${rupees(m[2])} to ${rupees(m[3])}. The trade is not blocked.${checkedIn(m[4])}`],
    ],
    SL_RAISED: [
        [/^(.*): stop (\d+) → (\d+)$/, m => `Stop loss moved from ${rupees(m[2])} to ${rupees(m[3])} (${m[1]}).`],
        [/^(.*) → stop (\d+) \(was (\d+)\)$/, m => `Stop loss moved from ${rupees(m[3])} to ${rupees(m[2])} (${m[1]}).`],
        [/^waiting call, caller (\S+)$/, () => `The caller moved the stop loss before entry.`],
    ],
    LEVELS_SET: [
        [/^by hand: stop (\d+) target (\d+)$/, m => `Set by hand on the dashboard: stop loss ${rupees(m[1])}, target ${rupees(m[2])}.`],
    ],
    ACTIVE: [
        [/^caller (\S+) premium=(\d+) limit=(\d+)$/, m =>
            Number(m[2]) > Number(m[3])
                ? `Caller confirmed. Live price ${rupees(m[2])} is already above the buy limit ${rupees(m[3])} (entry + cap): the order waits and fills only if the price comes back before the wait ends.`
                : `Caller confirmed. Live price ${rupees(m[2])}. Buy order up to ${rupees(m[3])} (entry + cap).`],
        [/^caller (\S+) limit=(\d+)$/, m => `Caller confirmed. No live price yet. Buy order up to ${rupees(m[2])} (entry + cap).`],
        [/^caller (\S+) premium=(\d+)$/, m => `Caller confirmed at live price ${rupees(m[2])}.`],
        [/^caller (\S+)$/, () => `Caller confirmed. Buying on the next price.`],
    ],
    CONFIRMED_IN_TRADE: [
        [/^caller (\S+)$/, () => 'Caller confirmed, already in the trade. Nothing more is bought.'],
    ],
    TARGETS_SET: [
        [/^targets \[([\d ]+)\] \(were \[([\d ]*)\]\)$/, m =>
            `Targets set to ${m[1].split(' ').map(rupees).join(', ')}` +
            (m[2] ? ` (were ${m[2].split(' ').map(rupees).join(', ')}).` : '.')],
        [/^targets from LLM \[([\d ]+)\] \(were \[([\d ]*)\]\)$/, m =>
            `The pattern read missed the caller's targets; the LLM read ${m[1].split(' ').map(rupees).join(', ')}` +
            (m[2] ? ` (was ${m[2].split(' ').map(rupees).join(', ')}).` : '.')],
    ],
    ENTRY_MODIFIED: [
        [/^caller (\S+): entry (\d+)→(\d+), stop (\d+)→(\d+)(?:, (default )?targets \[([\d ]+)\]→\[([\d ]+)\].*)?$/, m =>
            `The caller moved the entry ${rupees(m[2])} → ${rupees(m[3])}: stop loss ${rupees(m[4])} → ${rupees(m[5])}` +
            (m[7] ? `, ${m[6] ? 'default ' : ''}targets ${m[7].split(' ').map(rupees).join(', ')} → ${m[8].split(' ').map(rupees).join(', ')}` : '') + '.'],
        [/^targets of the message not used: (.*)$/, m => `The targets of the entry change were not used: ${m[1]}.`],
    ],
    REBASED: [
        [/^Active at premium (\d+), at or below stop (\d+): stop (\d+)→(\d+)(?:, default targets \[([\d ]+)\]→\[([\d ]+)\])? \(same distance from entry (\d+)\)$/, m =>
            `Caller confirmed with the price ${rupees(m[1])} below the stop loss ${rupees(m[2])}: buying anyway, stop loss moved to ${rupees(m[4])}` +
            (m[5] ? `, default target ${m[5].split(' ').map(rupees).join(', ')} → ${m[6].split(' ').map(rupees).join(', ')}` : '') +
            ` (same distance as the call's entry ${rupees(m[7])}).`],
        [/^filled at (\d+): stop (\d+), targets \[([\d ]*)\]$/, m =>
            `Filled at ${rupees(m[1])}: stop loss ${rupees(m[2])}${m[3] ? `, targets ${m[3].split(' ').map(rupees).join(', ')}` : ''}.`],
    ],
    LATE_FILL: [
        [/^fill (\d+) is (\d+) above entry (\d+): stop (\d+)(?:→(\d+)| unchanged), targets unchanged \[[\d ]*\]$/, m =>
            `Bought ${rupees(m[2])} above the caller's entry ${rupees(m[3])}: stop loss ` +
            (m[5] ? `moved ${rupees(m[4])} → ${rupees(m[5])}` : `stays ${rupees(m[4])}`) + ', targets unchanged.'],
        [/^fill (\d+) is (\d+) above entry (\d+): stop (\d+)→(\d+), T1 (\d+)→(\d+)$/, m =>
            `Bought ${rupees(m[2])} above the caller's entry ${rupees(m[3])}: stop loss moved ${rupees(m[4])} → ${rupees(m[5])}` +
            (m[6] !== '0' ? `, first target ${rupees(m[6])} → ${rupees(m[7])}.` : '.')],
    ],
    NO_PRICE_CHECK: [
        [/^no price of (\S+) within (\d+)s of Active$/, m =>
            `No live price of ${m[1]} within ${m[2]} s of the caller's Active: buying at the limit without checking the price.`],
    ],
    AT_STOP_WAITING: [
        [/^premium (\d+) at stop (\d+), still waiting for Active$/, m =>
            `Price ${rupees(m[1])} touched the stop loss ${rupees(m[2])}. Still waiting for the caller; not cancelled.`],
        [/^premium (\d+) at stop (\d+), still waiting for entry (\d+)$/, m =>
            `Price ${rupees(m[1])} touched the stop loss ${rupees(m[2])}. Still waiting for the entry ${rupees(m[3])}; not cancelled.`],
    ],
};

RULES.REPLACED = [
    ...RULES.ARMED,
    [/^(.*); entry order cancelled, waiting for a new Active$/, m => `The caller edited the call (${m[1]}). The entry order was cancelled; waiting for a new Active.`],
];

/** Longer explanation of a step, for the row tooltip; "" when none. */
export function hint(event: string): string {
    if (event === 'FIRST_TICK') {
        return "First price age: time from the exchange's stamp on this price to our server. "
            + 'The first price after subscribing is often a snapshot of the last update, so it can be older than the live feed delay. '
            + 'Server clock not NTP-corrected.';
    }
    return '';
}

/** "₹175.00", or "₹175.00–₹180.00" for a range call. */
function entryText(low: string, high?: string): string {
    return high ? `${rupees(low)}–${rupees(high)}` : rupees(low);
}

/** Entry (range top for a range call) and stop (paise) from a call's ARMED detail, if it has them. */
export function armedLevels(detail: string): { entry: number; entryHigh?: number; stop: number } | null {
    const m = /above (\d+)(?: to (\d+))? SL (\d+)/.exec(detail);
    if (!m) return null;
    return m[2] ? { entry: Number(m[1]), entryHigh: Number(m[2]), stop: Number(m[3]) } : { entry: Number(m[1]), stop: Number(m[3]) };
}

/** Plain-words text of an event's detail; the raw detail when no rule matches. */
export function describe(event: string, detail: string): string {
    const d = detail.trim();
    for (const [re, fn] of RULES[event] ?? []) {
        const m = re.exec(d);
        if (m) return fn(m);
    }
    if (event === 'CALL') return d ? `Message read as: ${d}` : 'Message read.';
    if (event === 'EDIT') return d ? `Caller edited the call: ${d}` : 'Caller edited the call.';
    return d;
}
