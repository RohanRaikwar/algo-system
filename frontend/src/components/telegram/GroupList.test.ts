import { describe, expect, it } from 'vitest';
import { initials } from './GroupList';

describe('initials', () => {
    it('reads styled Unicode titles', () => {
        expect(initials('𝗦𝗧𝗢𝗖𝗞 𝗜𝗗𝗘𝗔𝗦 𝗕𝗬 𝗧𝗖𝗜 🎯')).toBe('SI');
        expect(initials('🎯 𝗧𝗖𝗜')).toBe('TC');
    });
    it('keeps plain titles', () => {
        expect(initials('TRADER HIMANSHU')).toBe('TH');
        expect(initials('Indian Operator Live')).toBe('IO');
        expect(initials('🔥🔥')).toBe('TG');
    });
});
