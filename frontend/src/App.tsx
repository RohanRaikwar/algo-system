import { useState, useEffect, type ReactNode } from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Navigate, Route, Routes, useLocation } from 'react-router-dom';
import { useAppStore } from './store/useAppStore';
import { useAuthStore } from './store/useAuthStore';
import { renewSession } from './services/api';
import { LoginScreen } from './components/auth/LoginScreen';
import { FingerprintEnroll } from './components/auth/FingerprintEnroll';
import { useWebSocket } from './hooks/useWebSocket';
import { useSignalStore } from './store/useSignalStore';
import { fetchSignals } from './services/api';
import { useConfigQuery } from './hooks/useConfigQuery';
import { initPushOnOpen } from './services/push';
import { holdWakeLock } from './services/wakeLock';
import { useWakeStore } from './store/useWakeStore';
import { usePushStore } from './store/usePushStore';
import { startMarketStatusPoll } from './store/useMarketStatusStore';
import { PHONE_PORTRAIT_QUERY, useMediaQuery } from './hooks/useMediaQuery';
import { Header } from './components/layout/Header';
import { StatusBar } from './components/layout/StatusBar';
import { MobileNav } from './components/layout/MobileNav';
import { SettingsModal } from './components/settings/SettingsModal';
import { AlertSetupDialog } from './components/layout/AlertSetupDialog';
import { DashboardPage } from './pages/DashboardPage';
import { SignalsPage } from './pages/SignalsPage';
import { HealthPage } from './pages/HealthPage';
import { TelegramPage } from './pages/TelegramPage';
import { OptionChainPage } from './pages/OptionChainPage';
import { cn } from '@/lib/utils';

const queryClient = new QueryClient({
    defaultOptions: { queries: { refetchOnWindowFocus: false } },
});

function AppShell() {
    const setConfig = useAppStore(s => s.setConfig);
    const setSelectedToken = useAppStore(s => s.setSelectedToken);
    const setSelectedTF = useAppStore(s => s.setSelectedTF);
    const [settingsOpen, setSettingsOpen] = useState(false);
    const isDashboard = useLocation().pathname === '/';
    // Phone portrait: each page draws its own top bar (chart bar or PageAppBar).
    const isPhone = useMediaQuery(PHONE_PORTRAIT_QUERY);

    // Connect WebSocket
    useWebSocket();

    // Sliding session: renew while the tab is active so an in-use session never
    // expires mid-use (server slides on every request; this covers an idle tab
    // within the 30-min window). On a failed renew, drop back to the login.
    const logout = useAuthStore(s => s.logout);
    useEffect(() => {
        let alive = true;
        const ping = async () => {
            if (document.visibilityState !== 'visible') return;
            const ok = await renewSession();
            if (alive && !ok) logout();
        };
        const id = window.setInterval(ping, 5 * 60 * 1000);
        document.addEventListener('visibilitychange', ping);
        return () => {
            alive = false;
            window.clearInterval(id);
            document.removeEventListener('visibilitychange', ping);
        };
    }, [logout]);

    // One market-status poller for every status display.
    useEffect(() => startMarketStatusPoll(), []);

    // Ask for notification permission on open, like a native app.
    const setPushState = usePushStore(s => s.setState);
    useEffect(() => initPushOnOpen(setPushState), [setPushState]);

    // Keep the screen on while the app is shown, if chosen (header sun/moon).
    const keepAwake = useWakeStore(s => s.want);
    const setAwakeHeld = useWakeStore(s => s.setHeld);
    useEffect(() => (keepAwake ? holdWakeLock(setAwakeHeld) : undefined), [keepAwake, setAwakeHeld]);

    // Preload signal history so chart markers show without visiting Signals.
    const mergeSignals = useSignalStore(s => s.mergeSignals);
    useEffect(() => {
        fetchSignals(500).then(mergeSignals).catch(() => {});
    }, [mergeSignals]);

    // Fetch config via React Query
    const { data: cfg, isLoading: cfgLoading, isError: cfgError } = useConfigQuery();

    // Apply config when loaded
    useEffect(() => {
        if (!cfg) return;
        setConfig(cfg);
        if (cfg.tokens.length > 0) setSelectedToken(cfg.tokens[0]);
        if (cfg.tfs.length > 0) setSelectedTF(cfg.tfs[0]);
    }, [cfg, setConfig, setSelectedToken, setSelectedTF]);

    // "/" or "i" opens indicator settings on the dashboard (TradingView convention).
    // Ignored while typing in a field or when a modifier is held.
    useEffect(() => {
        if (!isDashboard) return;
        const onKey = (e: KeyboardEvent) => {
            if (e.ctrlKey || e.metaKey || e.altKey || e.repeat) return;
            if (e.key !== '/' && e.key !== 'i' && e.key !== 'I') return;
            const t = e.target as HTMLElement | null;
            if (t && (t.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(t.tagName))) return;
            e.preventDefault();
            setSettingsOpen(true);
        };
        document.addEventListener('keydown', onKey);
        return () => document.removeEventListener('keydown', onKey);
    }, [isDashboard]);

    // Apply defaults on config fetch error
    useEffect(() => {
        if (cfgError && !cfg) {
            const defaults = { tfs: [60, 300, 900], tokens: ['NSE:99926000'], indicators: ['EMA_6', 'EMA_9', 'EMA_21'] };
            setConfig(defaults);
        }
    }, [cfgError, cfg, setConfig]);

    // Loading state — all hooks must be declared ABOVE this early return
    if (cfgLoading) {
        return (
            <div className="flex h-screen items-center justify-center font-sans text-sg-muted">
                Loading…
            </div>
        );
    }

    return (
        <div className={cn(
            'flex flex-col min-h-[100dvh]',
            // Dashboard: the chart owns the viewport, nothing scrolls. The document
            // itself never scrolls either; otherwise a phone swipe drags the page
            // and shows body background under the tab bar.
            isDashboard && 'h-[100dvh] overflow-hidden [:is(html,body):has(&)]:h-full [:is(html,body):has(&)]:overflow-hidden [:is(html,body):has(&)]:overscroll-none',
        )}>
            {!isPhone && <Header />}
            <main className={cn(
                'w-full mx-auto',
                isDashboard
                    ? 'flex-[1_1_auto] flex flex-col min-h-0 max-w-none p-0'
                    : 'flex-[1_0_auto] max-w-[1600px] pt-[20px] px-[24px] pb-[28px] lte-900:p-[16px] lte-640:p-[12px]',
            )}>
                <Routes>
                    <Route path="/" element={<DashboardPage onOpenIndicators={() => setSettingsOpen(true)} />} />
                    <Route path="/signals" element={<SignalsPage />} />
                    <Route path="/telegram" element={<TelegramPage />} />
                    <Route path="/telegram/:chatId" element={<TelegramPage />} />
                    <Route path="/options" element={<OptionChainPage />} />
                    <Route path="/health" element={<HealthPage />} />
                    <Route path="*" element={<Navigate to="/" replace />} />
                </Routes>
            </main>
            <StatusBar inline />
            <MobileNav />
            <SettingsModal open={settingsOpen} onClose={() => setSettingsOpen(false)} />
            <AlertSetupDialog />
            <FingerprintEnroll />
        </div>
    );
}

/** Blocks app routes until a session exists. While the startup check runs it
 *  shows a splash; when locked it redirects to /login, remembering the target. */
function RequireAuth({ children }: { children: ReactNode }) {
    const status = useAuthStore(s => s.status);
    const loc = useLocation();
    if (status === 'checking') {
        return (
            <div className="flex h-screen items-center justify-center font-sans text-sg-muted">
                Loading…
            </div>
        );
    }
    if (status === 'locked') {
        return <Navigate to="/login" replace state={{ from: loc.pathname + loc.search }} />;
    }
    return <>{children}</>;
}

export default function App() {
    const init = useAuthStore(s => s.init);
    const status = useAuthStore(s => s.status);
    useEffect(() => {
        init();
    }, [init]);

    return (
        <QueryClientProvider client={queryClient}>
            <Routes>
                <Route
                    path="/login"
                    element={status === 'authed' ? <Navigate to="/" replace /> : <LoginScreen />}
                />
                <Route
                    path="/*"
                    element={
                        <RequireAuth>
                            <AppShell />
                        </RequireAuth>
                    }
                />
            </Routes>
        </QueryClientProvider>
    );
}
