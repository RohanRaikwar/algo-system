package stratengine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"trading-systemv1/internal/markethours"
	"trading-systemv1/internal/model"
	"trading-systemv1/internal/strategy"
)

// positionCommander is the strategy side of a dashboard command.
type positionCommander interface {
	exitRequester
	SetLevels(side strategy.PositionSide, fnoToken string, e strategy.LevelEdit) error
}

// manualExit is the reason of an exit asked for on the dashboard.
const manualExit = "MANUAL EXIT"

// positionCommand applies a dashboard command (move stop/target, exit) to a
// position. It returns the exit signal to send, if any. For a real-order
// strategy only an exit is taken ("Sell now", realExitAllowed); its stop
// and target are never edited from the dashboard.
func (svc *Service) positionCommand(payload string, now time.Time) (*strategy.Signal, error) {
	var cmd model.PositionCommand
	if err := json.Unmarshal([]byte(payload), &cmd); err != nil {
		return nil, fmt.Errorf("bad payload: %w", err)
	}
	if err := cmd.Validate(); err != nil {
		return nil, err
	}
	switch {
	case svc.isRealStrategy(cmd.Strategy) && cmd.Action != model.PositionExit:
		return nil, fmt.Errorf("%s places real orders; its levels are not edited from the dashboard", cmd.Strategy)
	case cmd.TS.IsZero() || now.Sub(cmd.TS) > exitRequestMaxAge:
		return nil, fmt.Errorf("stale command from %s", cmd.TS.Format(time.RFC3339))
	}
	if svc.isRealStrategy(cmd.Strategy) {
		if err := realExitAllowed(cmd, now); err != nil {
			return nil, err
		}
	}
	c := svc.positionCommanderFor(cmd.Strategy)
	if c == nil {
		return nil, fmt.Errorf("%s not running", cmd.Strategy)
	}
	sig, err := svc.positionCommandVia(c, cmd)
	if err == nil && sig == nil && strategy.IsTelegramStrategy(cmd.Strategy) {
		svc.saveTGPosition(context.Background(), cmd.Strategy) // a hand stop must survive a restart
	}
	return sig, err
}

// realExitAllowed checks a "Sell now" of a real-order strategy: asked for by
// a logged-in user, naming the contract they saw (never a newer trade on the
// same side), while the market can take the order.
func realExitAllowed(cmd model.PositionCommand, now time.Time) error {
	switch {
	case !cmd.LoggedIn:
		return fmt.Errorf("%s places real orders: selling needs the dashboard login (TG_ADMIN_PIN)", cmd.Strategy)
	case cmd.FNOToken == "":
		return fmt.Errorf("%s places real orders: the command names no contract", cmd.Strategy)
	case !markethours.IsMarketOpen(now):
		return fmt.Errorf("%s: market closed, nothing sold", cmd.Strategy)
	}
	return nil
}

func (svc *Service) positionCommanderFor(name string) positionCommander {
	if tg := svc.tgByName(name); tg != nil {
		return tg
	}
	return nil
}

func (svc *Service) positionCommandVia(c positionCommander, cmd model.PositionCommand) (*strategy.Signal, error) {
	side, tok := strategy.PositionSide(cmd.Side), svc.unqualifyToken(cmd.FNOToken)
	if cmd.Action == model.PositionExit {
		sig := c.ExitRequested(side, tok, manualExit)
		if sig == nil {
			return nil, fmt.Errorf("no open %s %s position", cmd.Strategy, cmd.Side)
		}
		return sig, nil
	}
	e := strategy.LevelEdit{IndexStop: cmd.IndexStop, IndexTarget: cmd.IndexTarget, IndexTrail: cmd.IndexTrail, FNOSL: cmd.FNOSL, FNOTarget: cmd.FNOTarget}
	return nil, c.SetLevels(side, tok, e)
}

// applyPositionCommand runs one dashboard command and sends the exit it made.
func (svc *Service) applyPositionCommand(ctx context.Context, payload string, now time.Time) {
	sig, err := svc.positionCommand(payload, now)
	if err != nil {
		log.Printf("[stratengine] position command refused: %v", err)
		var cmd model.PositionCommand
		if json.Unmarshal([]byte(payload), &cmd) == nil && cmd.Action == model.PositionExit && svc.isRealStrategy(cmd.Strategy) {
			svc.operatorAlert(fmt.Sprintf("Sell now on the dashboard did nothing: %v", err))
		}
		return
	}
	if sig != nil {
		log.Printf("[stratengine] 🚪 manual exit %s %s", sig.StrategyName, sig.Side)
		if strategy.IsTelegramStrategy(sig.StrategyName) {
			// Saved until the position is closed, so a restart finishes it.
			svc.sendTGExit(ctx, model.TGFollowUp{Action: model.TGExit, Text: manualExit, ReceivedAt: now}, *sig)
			return
		}
		svc.tfEngine.SendSignal(*sig)
		return
	}
	svc.publishLiveOrders(ctx)
}

// positionCommandLoop applies dashboard commands, resubscribing if the
// subscription drops.
func (svc *Service) positionCommandLoop(ctx context.Context) {
	client := svc.redisWriter.Client()
	backoff := time.Second
	for ctx.Err() == nil {
		sub := client.Subscribe(ctx, model.PositionCommandChannel)
		for msg := range sub.Channel() {
			backoff = time.Second
			svc.applyPositionCommand(ctx, msg.Payload, time.Now())
		}
		_ = sub.Close()
		if ctx.Err() != nil {
			return
		}
		log.Printf("[stratengine] ⚠️  %s subscription closed — resubscribing in %s", model.PositionCommandChannel, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}
