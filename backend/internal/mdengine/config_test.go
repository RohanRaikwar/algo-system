package mdengine

import "testing"

// setAngelCreds sets the four Angel One env vars so LoadConfig's production
// validation passes in tests that only care about token derivation.
func setAngelCreds(t *testing.T) {
	t.Helper()
	t.Setenv("ANGEL_API_KEY", "key")
	t.Setenv("ANGEL_CLIENT_CODE", "code")
	t.Setenv("ANGEL_PASSWORD", "pass")
	t.Setenv("ANGEL_TOTP_SECRET", "totp")
}

func TestConfigValidate_RequiresCredentials(t *testing.T) {
	cfg := Config{
		AngelAPIKey:     "",
		AngelClientCode: "",
		EnabledTFs:      []int{60},
		RedisAddr:       "localhost:6379",
		SQLitePath:      "data/candles.db",
		RedisPassword:   "",
		MetricsAddr:     ":9090",
		AngelPassword:   "",
		AngelTOTPSecret: "",
	}

	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected validation error for missing credentials")
	}
}

func TestConfigValidate_RequiresAtLeastOneTF(t *testing.T) {
	cfg := Config{
		AngelAPIKey:     "key",
		AngelClientCode: "code",
		EnabledTFs:      nil,
	}
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected validation error for empty TF list")
	}
}

func TestLoadConfig_Persist1sTokensAreTheIndexes(t *testing.T) {
	setAngelCreds(t)
	t.Setenv("INDEX_TOKEN", "")
	t.Setenv("UNDERLYINGS", "NIFTY,SENSEX")
	got := LoadConfig().Persist1sTokens
	if len(got) != 2 || !got["99926000"] || !got["99919000"] {
		t.Fatalf("Persist1sTokens = %v, want NIFTY and SENSEX", got)
	}
}

// Only the indexes build candles by default: no option data is stored.
func TestLoadConfig_CandleTokensAreTheIndexes(t *testing.T) {
	setAngelCreds(t)
	t.Setenv("INDEX_TOKEN", "")
	t.Setenv("UNDERLYINGS", "NIFTY,SENSEX")
	t.Setenv("CANDLE_TOKENS", "")
	got := LoadConfig().CandleTokens
	if len(got) != 2 || !got["99926000"] || !got["99919000"] {
		t.Fatalf("CandleTokens = %v, want only NIFTY and SENSEX", got)
	}
	t.Setenv("CANDLE_TOKENS", "99926000")
	if got := LoadConfig().CandleTokens; len(got) != 2 || !got["99919000"] {
		t.Fatalf("CANDLE_TOKENS override = %v, want SENSEX added", got)
	}
}

// A third index (BANKNIFTY) builds and persists candles like the others.
func TestLoadConfig_CandleTokensWithBankNifty(t *testing.T) {
	setAngelCreds(t)
	t.Setenv("UNDERLYINGS", "")
	t.Setenv("INDEX_TOKEN", "NSE:99926000,BSE:99919000,NSE:99926009")
	t.Setenv("CANDLE_TOKENS", "")
	cfg := LoadConfig()
	for _, got := range []map[string]bool{cfg.CandleTokens, cfg.Persist1sTokens} {
		if len(got) != 3 || !got["99926000"] || !got["99919000"] || !got["99926009"] {
			t.Fatalf("tokens = %v, want NIFTY, SENSEX, BANKNIFTY", got)
		}
	}
}
