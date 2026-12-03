package tgsignal

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"trading-systemv1/internal/model"
)

// Defaults fill what a call leaves out: a stop ("Stoploss : PAID") and
// targets. Points are option premium points (1 point = 100 paise).
type Defaults struct {
	// SLPoints is the stop distance below the trigger per underlying
	// (TG_DEFAULT_SL_POINTS, e.g. SENSEX=30). It wins over SLPct. A small
	// premium (trigger at or below the points) gets half-entry levels
	// instead: stop trigger/2, target trigger×1.5 (smallPremium, up to
	// twice the points).
	SLPoints map[string]int64
	// SLPct is the stop % below the trigger for an underlying without
	// points (TG_DEFAULT_SL_PCT). 0 = such calls are refused.
	SLPct int64
	// TargetPoints are the targets above the trigger, per underlying, for
	// a call that gives none (TG_DEFAULT_TARGET_POINTS, e.g.
	// NIFTY=10,SENSEX=20). Key "*" = every underlying without its own
	// entry. Empty = none.
	TargetPoints map[string][]int64
}

// stopFor is the default stop for a call on underlying with trigger, 0
// when there is none (the call is refused).
func (d Defaults) stopFor(underlying string, trigger int64) int64 {
	if pts := d.SLPoints[strings.ToUpper(underlying)]; pts > 0 {
		if d.smallPremium(underlying, trigger) {
			return trigger / 2
		}
		return trigger - pts*100
	}
	if d.SLPct > 0 {
		return trigger * (100 - d.SLPct) / 100
	}
	return 0
}

// smallPremium reports a trigger at or below twice its underlying's
// default stop points (SENSEX ₹13 or ₹55 with 30 points): the points
// would take more than half the premium, so the defaults are half the
// entry below and above it. At twice the points both rules give the same
// stop, so the levels do not jump.
func (d Defaults) smallPremium(underlying string, trigger int64) bool {
	pts := d.SLPoints[strings.ToUpper(underlying)]
	return pts > 0 && trigger > 0 && trigger <= 2*pts*100
}

// withDefaultSL gives a regex call without a stop (ErrNoSL) the default
// stop. No default for its underlying keeps the refusal.
func withDefaultSL(rx model.TGSignal, rxErr error, d Defaults) (model.TGSignal, error) {
	if !errors.Is(rxErr, ErrNoSL) {
		return rx, rxErr
	}
	sl := d.stopFor(rx.Underlying, rx.TriggerPaise)
	if sl <= 0 {
		return rx, rxErr
	}
	rx.SLPaise, rx.SLDefault = sl, true
	return rx, rx.Validate()
}

// llmWithDefaultSL does the same for the LLM's reading of a new call, so
// both readers still have to agree on the rest.
func llmWithDefaultSL(r LLMResult, d Defaults) LLMResult {
	if r.Kind != "new_call" || toPaise(cleanPrice(r.SL)) > 0 {
		return r
	}
	trig := toPaise(cleanPrice(r.Trigger))
	if trig <= 0 {
		return r
	}
	sl := d.stopFor(normalizeUnderlying(r.Underlying), trig)
	if sl <= 0 {
		return r
	}
	r.SL, r.slDefault = fmt.Sprintf("%d.%02d", sl/100, sl%100), true
	return r
}

// withDefaultTargets gives a call without targets the default ones of
// its underlying (else the "*" ones).
func withDefaultTargets(c model.TGSignal, d Defaults) model.TGSignal {
	if len(c.Targets) > 0 || c.TriggerPaise <= 0 {
		return c
	}
	if d.smallPremium(c.Underlying, c.TriggerPaise) {
		c.Targets, c.TargetsDefault = []int64{c.TriggerPaise + c.TriggerPaise/2}, true
		return c
	}
	pts, ok := d.TargetPoints[strings.ToUpper(c.Underlying)]
	if !ok {
		pts = d.TargetPoints["*"]
	}
	if len(pts) == 0 {
		return c
	}
	for _, p := range pts {
		c.Targets = append(c.Targets, c.TriggerPaise+p*100)
	}
	c.TargetsDefault = true
	return c
}

// parseSLPoints reads "NIFTY=15,SENSEX=30,BANKNIFTY=30".
func parseSLPoints(s string) (map[string]int64, error) {
	out := map[string]int64{}
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "off") {
		return out, nil
	}
	for _, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if !ok || err != nil || n <= 0 || strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("bad entry %q (want INDEX=points)", part)
		}
		out[strings.ToUpper(strings.TrimSpace(k))] = n
	}
	return out, nil
}

// parseTargetPoints reads "NIFTY=10,SENSEX=20,BANKNIFTY=20/30" (several
// targets of one underlying split by "/"), or the older "20,30" for every
// underlying (key "*"). Targets are ascending points above 0.
func parseTargetPoints(s string) (map[string][]int64, error) {
	out := map[string][]int64{}
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "off") {
		return out, nil
	}
	if !strings.Contains(s, "=") {
		list, err := ascendingPoints(strings.Split(s, ","))
		if err != nil {
			return nil, fmt.Errorf("bad target points %q (want ascending numbers above 0)", s)
		}
		out["*"] = list
		return out, nil
	}
	for _, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		k = strings.ToUpper(strings.TrimSpace(k))
		list, err := ascendingPoints(strings.Split(v, "/"))
		if !ok || k == "" || err != nil {
			return nil, fmt.Errorf("bad entry %q (want INDEX=points, e.g. NIFTY=10 or BANKNIFTY=20/30)", part)
		}
		out[k] = list
	}
	return out, nil
}

// ascendingPoints parses ascending point values above 0.
func ascendingPoints(parts []string) ([]int64, error) {
	var out []int64
	for _, part := range parts {
		n, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || n <= 0 || (len(out) > 0 && n <= out[len(out)-1]) {
			return nil, errors.New("not ascending points above 0")
		}
		out = append(out, n)
	}
	return out, nil
}
