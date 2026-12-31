import { describe, expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { NeedLevels } from './NeedLevels';

const checked = (c: Parameters<typeof NeedLevels>[0]['channel']) =>
    [...renderToStaticMarkup(<NeedLevels channel={c} onChange={() => {}} />).matchAll(/<[a-z]+ [^>]*role="switch"[^>]*>/g)]
        .map(m => [/aria-label="([^"]+)"/.exec(m[0])?.[1], /aria-checked="true"/.test(m[0])]);

describe('channel level switches', () => {
    it('are off by default and follow the channel', () => {
        expect(checked({})).toEqual([['Needs stop loss', false], ['Needs target', false]]);
        expect(checked({ need_sl: true })).toEqual([['Needs stop loss', true], ['Needs target', false]]);
        expect(checked({ need_target: true })).toEqual([['Needs stop loss', false], ['Needs target', true]]);
    });
});
