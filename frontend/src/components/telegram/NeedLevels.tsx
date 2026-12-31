import { Switch } from '@/components/ui/switch';
import type { TelegramChannel } from '../../services/api';

type Needs = Pick<TelegramChannel, 'need_sl' | 'need_target'>;

/** Buy only calls whose stop loss / target the caller gave ("SL VIP" waits). */
export function NeedLevels({ channel, onChange }: { channel: Needs; onChange: (patch: Needs) => void }) {
    return (
        <>
            <label className="flex items-center gap-[8px] cursor-pointer" title="On: a call that hides or misses its stop loss is not bought until the caller posts it. Off: we use our default stop loss.">
                <Switch checked={!!channel.need_sl} onCheckedChange={v => onChange({ need_sl: v || undefined })} aria-label="Needs stop loss" />
                Needs stop loss
            </label>
            <label className="flex items-center gap-[8px] cursor-pointer" title="On: a call that hides or misses its target is not bought until the caller posts it. Off: we use our default target.">
                <Switch checked={!!channel.need_target} onCheckedChange={v => onChange({ need_target: v || undefined })} aria-label="Needs target" />
                Needs target
            </label>
        </>
    );
}
