package stratengine

import (
	"testing"
)

func validBaseConfig() Config {
	return Config{
		SubscribeTokenKeys: []string{"NSE:99926000"},
		CallFNOToken:       "111",
		PutFNOToken:        "222",
	}
}

func TestConfigValidate_OK(t *testing.T) {
	cfg := validBaseConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
}

func TestConfigValidate_RequiresSubscribeTokens(t *testing.T) {
	cfg := validBaseConfig()
	cfg.SubscribeTokenKeys = nil
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected error with no index to subscribe")
	}
}

func TestLoadConfig_FNOTokensDefaultEmpty(t *testing.T) {
	t.Setenv("STRAT_CALL_FNO_TOKEN", "")
	t.Setenv("STRAT_PUT_FNO_TOKEN", "")
	cfg := LoadConfig()
	if cfg.CallFNOToken != "" || cfg.PutFNOToken != "" {
		t.Fatalf("FNO tokens default to %q/%q, want empty", cfg.CallFNOToken, cfg.PutFNOToken)
	}
}

func TestLoadConfig_MetricsAddrDefault(t *testing.T) {
	t.Setenv("STRAT_METRICS_ADDR", "")
	if got := LoadConfig().MetricsAddr; got != ":9096" {
		t.Fatalf("MetricsAddr default %q, want :9096", got)
	}
}
