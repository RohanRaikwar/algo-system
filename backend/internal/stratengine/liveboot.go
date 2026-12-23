package stratengine

import (
	"context"
	"fmt"
	"log"
	"sync"
	"sync/atomic"

	"trading-systemv1/pkg/smartconnect"
)

// liveBoot is the state of real-order arming. Real orders are never armed by
// env (STRAT_LIVE_ORDERS and STRAT_LIVE_STRATEGIES are ignored): every start
// is paper, and the dashboard's Real orders switch (saved in MEGA) logs in
// the Angel session, attaches it to the executor and starts the order
// socket and keep-warm (armLive). Which channels then place real orders is
// each channel's own Live switch.
type liveBoot struct {
	mu      sync.Mutex // serialises armLive
	armed   atomic.Bool
	arming  atomic.Bool
	want    atomic.Bool // the dashboard's Real orders switch
	errText atomic.Pointer[string]

	ctx           context.Context // Run's, for the goroutines armLive starts
	streamStarted atomic.Bool
	warmStarted   atomic.Bool
}

// liveOn reports whether the executor has a live Angel session attached.
func (svc *Service) liveOn() bool { return svc.live.armed.Load() }

// hasAngelCreds reports whether the server can log in to Angel at all.
func (svc *Service) hasAngelCreds() bool {
	c := svc.cfg
	return c.AngelAPIKey != "" && c.AngelClientID != "" && c.AngelPassword != "" && c.AngelTOTP != ""
}

func (svc *Service) armError() string {
	if p := svc.live.errText.Load(); p != nil {
		return *p
	}
	return ""
}

func (svc *Service) setArmError(msg string) {
	if msg == "" {
		svc.live.errText.Store(nil)
		return
	}
	svc.live.errText.Store(&msg)
}

// armLive logs in the Angel order session and attaches it to the executor,
// once per process. It blocks on the login, so callers run it off the
// message and tick paths. entriesOff keeps new real BUYs paper until the
// dashboard switch turns them on (used when a restored real position needs
// the broker but nobody asked for real orders).
func (svc *Service) armLive(entriesOff bool) error {
	svc.live.mu.Lock()
	defer svc.live.mu.Unlock()
	if svc.live.armed.Load() {
		return nil
	}
	if svc.orderExecutor == nil {
		return fmt.Errorf("no order executor")
	}
	if !svc.hasAngelCreds() {
		err := fmt.Errorf("no Angel credentials (ANGEL_API_KEY, ANGEL_CLIENT_CODE, ANGEL_PASSWORD, ANGEL_TOTP_SECRET)")
		svc.setArmError(err.Error())
		return err
	}
	svc.live.arming.Store(true)
	defer svc.live.arming.Store(false)

	c := svc.cfg
	log.Println("[stratengine] 🔑 arming real orders: logging in the Angel order session...")
	sm := smartconnect.NewSessionManager(c.AngelAPIKey, c.AngelClientID, c.AngelPassword, c.AngelTOTP, false)
	if err := sm.Login(); err != nil {
		err = fmt.Errorf("Angel login failed: %w", err)
		svc.setArmError(err.Error())
		log.Printf("[stratengine] ⚠️  %v", err)
		return err
	}
	sm.Start() // proactive refresh
	if entriesOff {
		svc.orderExecutor.SetRealEntriesOff(true)
	}
	if err := svc.orderExecutor.ArmLive(sm); err != nil {
		svc.setArmError(err.Error())
		return err
	}
	svc.sessionManager.Store(sm)
	svc.setArmError("")
	svc.live.armed.Store(true)
	log.Println("[stratengine] ✅ real orders armed: order session up")

	ctx := svc.live.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go svc.publishSessionHealth(ctx)
	svc.startOrderStream(ctx)
	svc.startKeepWarm(ctx)
	return nil
}

// enableRealOrders is the dashboard switch turned on: arm the session (if
// not yet), then let new real BUYs of Live channels through. The switch's
// latest value wins when on/off messages overlap.
func (svc *Service) enableRealOrders() {
	svc.live.want.Store(true)
	if err := svc.armLive(false); err != nil {
		svc.operatorAlert("Real orders could not be armed: " + err.Error())
		return
	}
	svc.orderExecutor.SetRealEntriesOff(!svc.live.want.Load())
	if svc.live.want.Load() {
		log.Printf("[stratengine] 💰 dashboard: real orders ON")
		svc.operatorAlert("Real orders switched ON from the dashboard")
	}
}

// disableRealOrders is the switch turned off: new BUYs are paper; open real
// trades keep their broker session and exit normally.
func (svc *Service) disableRealOrders() {
	svc.live.want.Store(false)
	if svc.orderExecutor.SetRealEntriesOff(true) && svc.liveOn() {
		log.Printf("[stratengine] ⏸ dashboard: new real orders OFF (paper only; open real trades still exit at the broker)")
		svc.operatorAlert("Real orders switched OFF from the dashboard: new entries are paper")
	}
}

// armForRestoredPositions arms the broker session at start when a real
// position was restored: its exits and stop need the broker even if real
// orders are switched off. New real BUYs still wait for the switch.
func (svc *Service) armForRestoredPositions() {
	if svc.orderExecutor == nil || !svc.orderExecutor.HasRealEntries() {
		return
	}
	log.Printf("[stratengine] a real position was restored: arming the broker session for its exits")
	go func() {
		if err := svc.armLive(!svc.live.want.Load()); err != nil {
			svc.operatorAlert("Restored real position but the broker session could not start: " + err.Error())
		}
	}()
}
