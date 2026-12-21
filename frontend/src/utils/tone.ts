/** Signed-value text tone, shared by the Signals tabs and tables. */
export type Tone = 'up' | 'down' | 'muted' | 'warn';

export const TONE_CLASS: Record<Tone, string> = {
    up: 'text-sg-profit',
    down: 'text-sg-loss',
    muted: 'text-sg-muted',
    warn: 'text-sg-warn',
};
