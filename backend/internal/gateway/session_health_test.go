package gateway

import "testing"

func TestOverallSessionHealth_PaperIsNeutral(t *testing.T) {
	got := overallSessionHealth(map[string]interface{}{
		"api_gateway": map[string]interface{}{"healthy": true},
		"stratengine": map[string]interface{}{"status": "paper"},
	})
	if got["all_healthy"] != true || got["total_sessions"] != 1 || got["healthy_sessions"] != 1 {
		t.Fatalf("paper must not count: %v", got)
	}
}

func TestOverallSessionHealth_MissingIsNotHealthy(t *testing.T) {
	got := overallSessionHealth(map[string]interface{}{
		"api_gateway": map[string]interface{}{"healthy": true},
		"stratengine": map[string]interface{}{"status": "unknown"},
	})
	if got["all_healthy"] != false || got["total_sessions"] != 2 {
		t.Fatalf("unknown must count as a problem: %v", got)
	}
}
