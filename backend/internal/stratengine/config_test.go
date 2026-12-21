package stratengine

import (
	"testing"
)

func validBaseConfig() Config {
	return Config{
		SubscribeTokenKeys: []string{"NSE:99926000"},
		LiveOrders:         false,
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

func TestConfigValidate_LiveOrdersRequireCredentials(t *testing.T) {
	cfg := validBaseConfig()
	cfg.LiveOrders = true
	cfg.AngelAPIKey = ""
	cfg.AngelClientID = ""
	cfg.AngelPassword = ""
	cfg.AngelTOTP = ""
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected credential validation error for live orders")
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

func TestParseLotsByIndex(t *testing.T) {
	if got := parseLotsByIndex("NIFTY=1, sensex=2"); got["NIFTY"] != 1 || got["SENSEX"] != 2 || len(got) != 2 {
		t.Errorf("got %v", got)
	}
	if got := parseLotsByIndex("off"); len(got) != 0 {
		t.Errorf("off: %v", got)
	}
	if got := parseLotsByIndex("NIFTY=x"); got["NIFTY"] != 1 || len(got) != 1 {
		t.Errorf("bad value: %v", got)
	}
}
