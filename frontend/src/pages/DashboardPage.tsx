import { useCallback, useEffect, useState } from 'react';
import { ErrorBoundary } from '../components/ErrorBoundary';
import { TradingChart } from '../components/chart/TradingChart';
import { useMediaQuery, PHONE_QUERY } from '../hooks/useMediaQuery';
import { Dialog, DialogBody, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { tokenLabel } from '../utils/helpers';
import { BottomSheet } from '../components/layout/BottomSheet';
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from '@/components/ui/resizable';
import { useDefaultLayout, type LayoutStorage } from 'react-resizable-panels';
import { OptionChainPanel, type Picked } from '../components/optionchain/OptionChainPanel';
import { OptionChart } from '../components/optionchain/OptionChart';
import { useAppStore } from '../store/useAppStore';

/** localStorage that never throws (private mode, blocked site data): the split just isn't remembered. */
const splitStorage: LayoutStorage = {
    getItem(key) {
        try {
            const v = localStorage.getItem(key);
            if (v) JSON.parse(v);
            return v;
        } catch {
            return null;
        }
    },
    setItem(key, value) {
        try {
            localStorage.setItem(key, value);
        } catch {
            // blocked storage
        }
    },
};

interface DashboardPageProps {
    onOpenIndicators?: () => void;
}

export function DashboardPage({ onOpenIndicators }: DashboardPageProps) {
    // Option chain opens in a modal; a picked contract's chart then takes
    // the right half of the screen beside the index chart.
    const [chainOpen, setChainOpen] = useState(false);
    const openChain = useCallback(() => setChainOpen(true), []);
    const [optionPick, setOptionPick] = useState<Picked | null>(null);
    // The split starts at 50/50; a dragged width is remembered in this browser.
    // Side by side on desktop, stacked (index on top) on phones; each remembers its own split.
    const splitWide = useDefaultLayout({ id: 'dashboard-option-split', onlySaveAfterUserInteractions: true, storage: splitStorage });
    const splitTall = useDefaultLayout({ id: 'dashboard-option-split-phone', onlySaveAfterUserInteractions: true, storage: splitStorage });
    const pickOption = useCallback((p: Picked) => { setOptionPick(p); setChainOpen(false); }, []);
    const selectedToken = useAppStore(s => s.selectedToken);
    // The picked contract belongs to the index it came from.
    useEffect(() => { setOptionPick(null); }, [selectedToken]);

    const isPhone = useMediaQuery(PHONE_QUERY);

    const indexChart = (
        <TradingChart
            onOpenIndicators={onOpenIndicators}
            onOpenOptionChain={openChain}
        />
    );

    return (
        <ErrorBoundary>
            <div className="relative flex flex-col flex-[1_1_auto] min-w-0 min-h-0">
                <div className="grid flex-[1_1_auto] min-h-0 grid-cols-[minmax(0,1fr)] lte-640:grid-rows-[minmax(0,1fr)] phone-land:grid-rows-[minmax(0,1fr)]">
                    {optionPick ? (
                        <ResizablePanelGroup
                            key={isPhone ? 'tall' : 'wide'}
                            orientation={isPhone ? 'vertical' : 'horizontal'}
                            className="min-h-0"
                            defaultLayout={(isPhone ? splitTall : splitWide).defaultLayout}
                            onLayoutChanged={(isPhone ? splitTall : splitWide).onLayoutChanged}
                        >
                            <ResizablePanel id="index" defaultSize="50%" minSize="25%" className="flex min-w-0 min-h-0">
                                {indexChart}
                            </ResizablePanel>
                            <ResizableHandle withHandle />
                            <ResizablePanel id="option" defaultSize="50%" minSize="25%" className="min-w-0 min-h-0">
                                <OptionChart key={optionPick.token} {...optionPick} fill onClose={() => setOptionPick(null)} />
                            </ResizablePanel>
                        </ResizablePanelGroup>
                    ) : indexChart}
                </div>
                {isPhone ? (
                    <BottomSheet open={chainOpen} onClose={() => setChainOpen(false)} title={`${tokenLabel(selectedToken)} option chain`}>
                        <OptionChainPanel variant="panel" onPick={pickOption} />
                    </BottomSheet>
                ) : (
                    <Dialog open={chainOpen} onOpenChange={setChainOpen}>
                        <DialogContent showCloseButton className="sm:max-w-[760px] w-[min(96vw,760px)]">
                            <DialogHeader>
                                <div>
                                    <DialogTitle>{tokenLabel(selectedToken)} option chain</DialogTitle>
                                    <DialogDescription>Click a CE or PE price to open its chart beside the index chart.</DialogDescription>
                                </div>
                            </DialogHeader>
                            <DialogBody>
                                <OptionChainPanel variant="panel" onPick={pickOption} />
                            </DialogBody>
                        </DialogContent>
                    </Dialog>
                )}
            </div>
        </ErrorBoundary>
    );
}
