// Market-state helpers for signal reporting: a strategy's automation
// context (none today) and reason-string parsing.

package stratengine

import (
	"strconv"
	"strings"

	"trading-systemv1/internal/strategy"
)

func (svc *Service) strategyAutomationContext(sig strategy.Signal) (strategy.EntryAutomationContext, bool) {
	// No registered strategy exposes its own automation context; callers
	// fall back to reason parsing.
	return strategy.EntryAutomationContext{}, false
}

func normalizeMarketStateValue(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "trending":
		return "trending"
	case "choppy":
		return "choppy"
	case "range":
		return "range"
	case "sideways":
		return "sideways"
	default:
		return ""
	}
}

func inferMarketStateFromReason(reason string) string {
	hay := strings.ToLower(strings.TrimSpace(reason))
	switch {
	case strings.Contains(hay, "range "):
		return "range"
	case strings.Contains(hay, "choppy"):
		return "choppy"
	case strings.Contains(hay, "sideways"):
		return "sideways"
	case strings.Contains(hay, "momentum"):
		return "trending"
	default:
		return ""
	}
}

func parseSignalClose(reason string) int64 {
	marker := "close="
	start := strings.Index(reason, marker)
	if start < 0 {
		return 0
	}
	rest := reason[start+len(marker):]
	end := len(rest)
	for i, r := range rest {
		if r < '0' || r > '9' {
			end = i
			break
		}
	}
	if end <= 0 {
		return 0
	}
	price, err := strconv.ParseInt(rest[:end], 10, 64)
	if err != nil {
		return 0
	}
	return price
}
