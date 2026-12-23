import { useEffect, useState } from 'react';
import { fetchBrokerLatency, runBrokerLatency, type BrokerLatencyResult } from '../../services/api';
import { latencyVerdict, ackComparison, orderDelayVerdict } from './brokerLatency';
import { useWSStore } from '../../store/useWSStore';
import { cn } from '@/lib/utils';
import { Button } from '@/components/ui/button';
import { Card as UICard } from '@/components/ui/card';

const TONE_TEXT = { ok: 'text-sg-profit', warn: 'text-sg-warn', bad: 'text-sg-loss' } as const;

function ms(v: number): string {
    return v > 0 ? `${v.toFixed(0)} ms` : '-';
}

function Line({ label, value }: { label: string; value: string }) {
    return (
        <div className="flex items-baseline justify-between gap-[12px] py-[5px] text-[0.86rem]">
            <span className="text-sg-muted">{label}</span>
            <span className="font-medium tabular-nums text-sg-text">{value}</span>
        </div>
    );
}

/** Button that times Angel One's API from the gateway host. Read-only: no orders. */
export function BrokerLatency() {
    const [res, setRes] = useState<BrokerLatencyResult | null>(null);
    const [busy, setBusy] = useState(false);
    const [err, setErr] = useState('');

    useEffect(() => {
        fetchBrokerLatency().then(setRes).catch(() => {});
    }, []);

    const run = async () => {
        setBusy(true);
        setErr('');
        try {
            setRes(await runBrokerLatency());
        } catch (e) {
            setErr(e instanceof Error ? e.message : 'Latency check failed');
        } finally {
            setBusy(false);
        }
    };

    const verdict = res ? latencyVerdict(res) : null;
    const acks = useWSStore(s => s.metrics?.orders?.place_ack);
    const cmp = acks && res ? ackComparison(acks.avg_ms, acks.count, res.reused_avg_ms) : null;
    return (
        <UICard variant="panel" render={<section />}>
            <header className="flex items-center justify-between gap-[10px] mb-[12px]">
                <h2 className="text-sg-text text-[0.95rem] font-semibold">Angel One latency</h2>
                <Button onClick={run} disabled={busy}>{busy ? 'Checking...' : 'Check Angel latency'}</Button>
            </header>
            {err && <p className="text-sg-loss text-[0.86rem] mb-[8px]">{err}</p>}
            {!res && !err && <p className="text-sg-faint text-[0.86rem]">Sends 6 read-only requests to Angel's API from the gateway host. No order is placed.</p>}
            {res && verdict && (
                <>
                    <p className={cn('text-[0.86rem] mb-[8px]', TONE_TEXT[verdict.tone])}>{verdict.text}</p>
                    <Line label="New connection: DNS" value={ms(res.cold.dns_ms)} />
                    <Line label="New connection: TCP connect" value={ms(res.cold.connect_ms)} />
                    <Line label="New connection: TLS" value={ms(res.cold.tls_ms)} />
                    <Line label="New connection: total" value={ms(res.cold.total_ms)} />
                    <Line label="Warm connection: average" value={ms(res.reused_avg_ms)} />
                    <Line label="Warm connection: slowest 5%" value={ms(res.reused_p95_ms)} />
                    <Line label="Warm connection: best / worst" value={`${ms(res.reused_min_ms)} / ${ms(res.reused_max_ms)}`} />
                    <p className="text-sg-faint text-[0.78rem] mt-[8px]">Measured from the gateway host at {new Date(res.at).toLocaleTimeString()}.</p>
                </>
            )}
            <div className="mt-[14px] pt-[10px] border-t border-solid border-sg-line-soft">
                <h3 className="text-sg-text text-[0.86rem] font-semibold mb-[4px]">Real orders: time to accepted (send to Angel's reply)</h3>
                {!acks || acks.recent.length === 0 ? (
                    <p className="text-sg-faint text-[0.8rem]">No real order since this service started (paper orders never reach Angel).</p>
                ) : (
                    <>
                        <Line label={`Last order`} value={ms(acks.last_ms)} />
                        <Line label={`Average of ${acks.count}`} value={ms(acks.avg_ms)} />
                        <Line label="Slowest 5% / worst" value={`${ms(acks.p95_ms)} / ${ms(acks.max_ms)}`} />
                        {cmp && <p className={cn('text-[0.82rem] mt-[6px]', TONE_TEXT[cmp.tone])}>{cmp.text}</p>}
                        <ul className="mt-[6px] text-[0.78rem] text-sg-muted">
                            {acks.recent.slice(0, 6).map((r, i) => (
                                <li key={i} className="tabular-nums">
                                    <div className="flex justify-between gap-[10px]">
                                        <span>{new Date(r.at).toLocaleTimeString()} {r.direction} {r.symbol}</span>
                                        <span className={r.ok ? '' : 'text-sg-loss'}>{ms(r.ms)}{r.ok ? '' : ' refused'}</span>
                                    </div>
                                    {r.total_ms ? (
                                        <div className="text-sg-faint text-[0.74rem]">
                                            Telegram to us ~{((r.tg_lag_ms ?? 0) / 1000).toFixed(1)} s · us to executor {ms(r.recv_to_exec_ms ?? 0)} · journal {ms(r.journal_ms ?? 0)} · persist {ms(r.persist_ms ?? 0)} · Angel {ms(r.ms)} · from our receive {ms(r.total_ms)}
                                            {(() => { const v = orderDelayVerdict(r); return v ? <span className={cn('block', TONE_TEXT[v.tone])}>{v.text}</span> : null; })()}
                                        </div>
                                    ) : null}
                                </li>
                            ))}
                        </ul>
                    </>
                )}
            </div>
        </UICard>
    );
}
