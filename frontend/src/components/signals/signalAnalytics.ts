import type { LiveOrderStatePayload, SignalRecord } from '../../types/signal';

// ── Types ──

export interface OpenOrder {
    strategy: string;
    side: string;
    instrument: string;
    buyPrice: number | null;
    currentPrice: number | null;
    entryTime: string;
    stoplossPrice: number | null;
    stoplossKind: string | null;
    /** Multi-leg basket leg id, strike and whether it was sold to open */
    leg?: string;
    strike?: number;
    short?: boolean;
    /** Traded option, e.g. NIFTY06OCT2622500PE */
    fnoSymbol?: string;
    /** Option token held (for dashboard commands) */
    fnoToken?: string;
    /** Premium target, rupees */
    targetPrice?: number | null;
    /** Index stop / target, rupees */
    indexStop?: number | null;
    indexTarget?: number | null;
    /** Index levels moved by hand */
    manual?: boolean;
    /** Real-order strategy: no level edits, only Sell now */
    real?: boolean;
    /** This trade was bought at the broker (false: a paper trade) */
    realEntry?: boolean;
    /** Units held */
    qty?: number;
}

export interface CompletedEvent {
    strategy: string;
    side: string;
    instrument: string;
    buyPrice: number | null;
    buyTime: string;
    exitPrice: number | null;
    exitTime: string;
    move: number | null;
    leg?: string;
    short?: boolean;
}

// ── Pure Helpers ──

export interface LegInfo {
    leg: string;
    strike: number;
    short: boolean;
}

const LEG_TAG = /^\[((LONG|SHORT)_(CE|PE)) (\d+)\]/;

/**
 * Multi-leg info for a signal: explicit fields from the live WS payload, or
 * the "[SHORT_CE 24200]" tag the backend puts in the reason (REST history).
 * Returns null for single-leg signals.
 */
export function legInfo(signal: SignalRecord): LegInfo | null {
    if (signal.leg) {
        return { leg: signal.leg, strike: signal.strike ?? 0, short: signal.short === true };
    }
    const m = signal.reason?.match(LEG_TAG);
    if (!m) return null;
    return { leg: m[1], strike: parseInt(m[4], 10), short: m[2] === 'SHORT' };
}

/** Infer CALL / PUT — prefers the explicit `side` field from backend. */
export function inferSide(signal: SignalRecord): string {
    if (signal.side && signal.side.length > 0) return signal.side.toUpperCase();
    const hay = `${signal.strategy} ${signal.reason}`.toUpperCase();
    if (hay.includes('CALL')) return 'CALL';
    if (hay.includes('PUT')) return 'PUT';
    return '—';
}

/**
 * Extract a display price from signal.
 * Prefers signal.price (FNO option LTP set by backend) over reason text.
 * Prices are in paise (int) from the backend, so divide by 100 for display.
 */
export function extractPrice(signal: SignalRecord): number | null {
    // Prefer FNO LTP set by backend (paise)
    if (signal.price && signal.price > 0) return signal.price / 100;

    // Fallback: parse from reason text (legacy / NSE close)
    const m = signal.reason?.match(/close[=:]?\s*(\d+)/i);
    if (m) return parseInt(m[1], 10) / 100;

    return null;
}

/**
 * Extract stoploss price from signal reason text.
 * Patterns: "stoploss set to 10400", "SL(10400)"
 * Returns price in rupees (paise / 100).
 */
export function extractStoploss(reason: string): number | null {
    // "stoploss set to 10400 (2nd candle High)"
    const m1 = reason?.match(/stoploss set to (\d+)/i);
    if (m1) return parseInt(m1[1], 10) / 100;

    // "SL(10400)"
    const m2 = reason?.match(/SL\((\d+)\)/i);
    if (m2) return parseInt(m2[1], 10) / 100;

    return null;
}

/**
 * Build the list of currently open (unmatched) orders.
 * An order is open if a BUY has no subsequent matching EXIT
 * (matched by strategy + exchange:token).
 */
function liveOrderKey(strategy: string, side: string, leg?: string): string {
    const base = `${strategy}|${side.toUpperCase()}`;
    return leg ? `${base}|${leg}` : base;
}

const paiseToRupees = (p?: number) => (p && p > 0 ? p / 100 : null);

/** Copies the live payload's exit levels and flags onto an open order. */
function applyLiveLevels(order: OpenOrder, live: LiveOrderStatePayload) {
    order.fnoToken = live.fno_token || order.fnoToken;
    order.targetPrice = paiseToRupees(live.target_price);
    order.indexStop = paiseToRupees(live.index_stop);
    order.indexTarget = paiseToRupees(live.index_target);
    order.manual = live.manual === true;
    order.real = live.real === true;
    order.realEntry = live.real_entry === true;
    order.qty = live.qty;
}

/** TELEGRAM_SIGNAL or a channel's own Telegram strategy (TG_VIKASH, …). */
export function isTelegramStrategy(name: string | undefined): boolean {
    return name === 'TELEGRAM_SIGNAL' || (name ?? '').startsWith('TG_');
}

export function buildOpenOrders(
    signals: SignalRecord[],
    liveOrdersByKey: Record<string, LiveOrderStatePayload> = {},
): OpenOrder[] {
    // signals are newest-first from store; process oldest-first
    const chronological = [...signals].reverse();

    // Track open positions: key → OpenOrder
    const open = new Map<string, OpenOrder>();

    for (const sig of chronological) {
        // Legs are journaled under their own option token, so this key
        // keeps the legs of a basket apart.
        const key = `${sig.strategy}|${sig.exchange}:${sig.token}`;
        const side = inferSide(sig);
        const li = legInfo(sig);
        const live = liveOrdersByKey[liveOrderKey(sig.strategy, side, li?.leg)];

        if (sig.action === 'BUY') {
            // Use backend-computed SL price (paise → rupees), fallback to reason parsing
            let sl: number | null = null;
            if (live?.stoploss_price && live.stoploss_price > 0) {
                sl = live.stoploss_price / 100;
            } else if (sig.stoploss_price && sig.stoploss_price > 0) {
                sl = sig.stoploss_price / 100;
            } else {
                sl = extractStoploss(sig.reason);
            }
            open.set(key, {
                strategy: sig.strategy,
                side,
                instrument: `${sig.exchange}:${sig.token}`,
                fnoSymbol: live?.fno_symbol || sig.fno_symbol || undefined,
                buyPrice: extractPrice(sig) ?? (live?.entry_fno_price ? live.entry_fno_price / 100 : null),
                currentPrice: live?.current_fno_price ? live.current_fno_price / 100 : null,
                entryTime: sig.created_at,
                stoplossPrice: sl,
                stoplossKind: live?.stoploss_kind || null,
                ...(li ? { leg: li.leg, strike: li.strike, short: li.short } : {}),
            });
        } else if (sig.action === 'EXIT') {
            open.delete(key);
        }

        // Legacy fallback: try to extract stoploss from any signal's reason
        const order = open.get(key);
        if (order && order.stoplossPrice === null) {
            const sl = extractStoploss(sig.reason);
            if (sl !== null) {
                order.stoplossPrice = sl;
            }
        }
    }

    for (const [key, order] of open) {
        const live = liveOrdersByKey[liveOrderKey(order.strategy, order.side, order.leg)];
        if (!live) {
            // A Telegram BUY whose order never filled (ENTRY_REFUSED) has no
            // live order: stratengine holds nothing, so it is not shown and
            // its SL/TGT/Exit buttons would only be refused.
            if (isTelegramStrategy(order.strategy)) open.delete(key);
            continue;
        }
        if (live.entry_fno_price && order.buyPrice === null) {
            order.buyPrice = live.entry_fno_price / 100;
        }
        if (live.current_fno_price && live.current_fno_price > 0) {
            order.currentPrice = live.current_fno_price / 100;
        }
        if (live.stoploss_price && live.stoploss_price > 0) {
            order.stoplossPrice = live.stoploss_price / 100;
        }
        if (live.stoploss_kind) {
            order.stoplossKind = live.stoploss_kind;
        }
        applyLiveLevels(order, live);
    }

    // Return newest-open first
    return Array.from(open.values()).reverse();
}

/**
 * Build completed trade events by pairing BUY → EXIT signals
 * (matched by strategy + exchange:token) in chronological order.
 */
export function buildCompletedEvents(signals: SignalRecord[]): CompletedEvent[] {
    const chronological = [...signals].reverse();
    const events: CompletedEvent[] = [];

    // Pending BUY signals waiting for a matching EXIT
    const pending = new Map<string, SignalRecord>();

    for (const sig of chronological) {
        const key = `${sig.strategy}|${sig.exchange}:${sig.token}`;

        if (sig.action === 'BUY') {
            pending.set(key, sig);
        } else if (sig.action === 'EXIT' && pending.has(key)) {
            const buy = pending.get(key)!;
            pending.delete(key);

            const buyP = extractPrice(buy);
            const exitP = extractPrice(sig);
            const side = inferSide(buy);
            const li = legInfo(buy);

            let move: number | null = null;
            if (buyP !== null && exitP !== null) {
                // Long option: P&L = exit − entry (premium appreciation).
                // Short leg (sold to open, bought to close): entry − exit.
                move = li?.short ? +(buyP - exitP).toFixed(2) : +(exitP - buyP).toFixed(2);
            }

            events.push({
                strategy: buy.strategy,
                side,
                instrument: `${buy.exchange}:${buy.token}`,
                buyPrice: buyP,
                buyTime: buy.created_at,
                exitPrice: exitP,
                exitTime: sig.created_at,
                move,
                ...(li ? { leg: li.leg, short: li.short } : {}),
            });
        }
    }

    // Return newest events first
    return events.reverse();
}
