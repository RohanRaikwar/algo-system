package tgsignal

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"trading-systemv1/config"
)

// Config holds env-parsed configuration for the tgsignal service.
type Config struct {
	RedisAddr     string
	RedisPassword string
	APIID         int    // TG_API_ID, from my.telegram.org
	APIHash       string // TG_API_HASH
	Phone         string // TG_PHONE, for tglogin only
	SessionPath   string // TG_SESSION_PATH, written by tglogin
	// SessionB64 seeds SessionPath on a fresh disk (production): the
	// session file as base64 (tglogin -export). An existing file wins, so
	// the volume's copy is reused across deploys.
	SessionB64 string
	// ChatIDs are the groups/channels whose calls are traded. Bot API
	// style ids (-1001234567890) and bare ids (1234567890) both work.
	ChatIDs []int64
	// MaxAge drops messages older than this, so calls recovered after a
	// restart or reconnect are never traded late.
	MaxAge time.Duration
	// LateExitMax is how long after it was posted a clear exit in a held
	// call's thread still sells (TG_LATE_EXIT_MAX, default 5m); 0 = older
	// than MaxAge only alerts.
	LateExitMax time.Duration
	// CatchUp fetches what was posted while tgsignal was down
	// (TG_CATCHUP, default on; needs the channel poll).
	CatchUp bool
	// JournalPath is the review log (SQLite): every message and verdict.
	JournalPath string

	// LLM reader (TG_LLM=on): any OpenAI-compatible chat API.
	LLM        bool
	LLMBaseURL string
	LLMAPIKey  string
	LLMModel   string
	LLMReason  string // reasoning_effort for reasoning models, "" = none
	// LLM budget and concurrency (TG_LLM_TPM, TG_LLM_RPM,
	// TG_LLM_CONCURRENCY). 0 TPM/RPM = no budget.
	LLMTPM, LLMRPM, LLMWorkers int
	// LLMTPD is each key's tokens-per-day limit (TG_LLM_TPD, 0 = learnt
	// from the provider's first tokens-per-day 429). LLMNoiseDayPct: noise
	// reads skip a key past this share of it (TG_LLM_NOISE_DAY_PCT, 80,
	// 0 = no gate).
	LLMTPD, LLMNoiseDayPct int
	// LLMCacheTTL reuses the reading of an identical prompt (same text,
	// same context) this long; 0 = off.
	LLMCacheTTL time.Duration
	// LLMExtra are more LLM APIs or keys (TG_LLM_2_*, TG_LLM_3_*, …, and
	// the older TG_LLM_FALLBACK_*). Each has its own budget; the
	// scheduler sends a read to the first one with budget left, so they
	// add up. A missing base URL or model takes the primary's.
	LLMExtra []LLMEndpoint
	// LLMCtx is the fast model that reads messages in a call's trade
	// context (TG_LLM_CTX_MODEL, …): its own queue, a small prompt, and the
	// main model only when it is unsure. Model "" = off (main model reads).
	LLMCtx       LLMEndpoint
	LLMCtxReason string
	// DefaultSLPct gives a call without a stop ("Stoploss : PAID") a stop
	// this % below its entry. 0 = such calls are refused.
	DefaultSLPct int64
	// DefaultSLPoints is the stop for a call without one, in premium
	// points below the trigger per underlying (TG_DEFAULT_SL_POINTS,
	// default NIFTY=10,SENSEX=30,BANKNIFTY=30). It wins over DefaultSLPct.
	DefaultSLPoints map[string]int64
	// DefaultTargetPoints are the targets for a call without any, in
	// premium points above the trigger per underlying
	// (TG_DEFAULT_TARGET_POINTS, default NIFTY=10,SENSEX=25,BANKNIFTY=25;
	// "off" = none).
	DefaultTargetPoints map[string][]int64
	// LLMTargetMaxR caps the LLM's targets for a regex call at entry + this
	// many times the call's risk (entry − stop): a farther one is a misread
	// (TG_LLM_TARGET_MAX_R, default 6, 0 = no cap).
	LLMTargetMaxR int64
	// LLMHedgeAfter: an exit, confirm or verify read still unanswered
	// after this is also sent to a second provider, first valid reply
	// wins (TG_LLM_HEDGE_AFTER, default 800ms, 0 = off; needs 2+
	// providers).
	LLMHedgeAfter time.Duration
	// FragmentWindow joins a call split over several posts sent within
	// it (TG_FRAGMENT_WINDOW, default 2m, 0 = off).
	FragmentWindow time.Duration
	// Vision reads call images (contract, levels) for the fragment join
	// (TG_VISION_MODEL; off when empty). Base URL and key default to the
	// main LLM's.
	VisionBaseURL, VisionAPIKey, VisionModel string
	// VisionMaxPerDay caps vision-model reads per chat a day; local OCR
	// reads first and is not capped (TG_VISION_MAX_PER_DAY, default 40).
	VisionMaxPerDay int
	// Learn: the lexicon learns post shapes from the LLM's reads
	// (TG_LEARN, default on; "off" disables). A shape acts locally once
	// the LLM read it as one action LearnMinAgree times (TG_LEARN_MIN_AGREE,
	// 5) on LearnMinDays IST days (TG_LEARN_MIN_DAYS, 2), never otherwise.
	Learn         bool
	LearnMinAgree int
	LearnMinDays  int
	// defaultsErr is a bad TG_DEFAULT_*_POINTS value, reported by Validate.
	defaultsErr error
	// PollInterval is how often each followed channel's difference is
	// fetched in market hours (TG_POLL_INTERVAL, default 1s, 0 = off;
	// 2s or slower for 30 min after a FLOOD_WAIT);
	// PollIdle outside them (TG_POLL_IDLE, default 30s). Telegram does
	// not push every update of a large channel.
	PollInterval, PollIdle time.Duration
	// PollCold is how often a channel with no open call (armed, waiting
	// or held) is polled in market hours (TG_POLL_COLD, default 2s; 0 or
	// at most PollInterval = every round). Fewer requests per round keep
	// the account under Telegram's FLOOD_WAIT limit; a channel with an
	// open call keeps PollInterval.
	PollCold time.Duration
	// PollRPS is the poller's request budget: getChannelDifference calls
	// a second for all channels together, one channel per tick (TG_POLL_RPS,
	// default 8). Hot channels go first; cold ones share the rest. A
	// FLOOD_WAIT halves it for a while.
	PollRPS float64
	// MEGA credentials (shared with the archiver). When set, the followed-
	// channel list is mirrored to MEGA on every edit and restored into Redis
	// on a fresh volume, so a new VM with an empty Redis keeps the dashboard's
	// channels instead of falling back to the thinner env seed. Empty = off.
	MegaEmail    string // MEGA_EMAIL
	MegaPassword string // MEGA_PASSWORD
	MegaRootDir  string // MEGA_ROOT_DIR, default "algo-archive"
}

// LoadConfig reads all environment variables and returns a Config.
func LoadConfig() Config {
	var ids []int64
	for _, s := range strings.Split(config.GetEnv("TG_CHAT_IDS", ""), ",") {
		if id, ok := normalizeChatID(s); ok {
			ids = append(ids, id)
		}
	}
	maxAge, err := time.ParseDuration(config.GetEnv("TG_MAX_AGE", "60s"))
	if err != nil || maxAge <= 0 {
		maxAge = 60 * time.Second
	}
	slPoints, slErr := parseSLPoints(config.GetEnv("TG_DEFAULT_SL_POINTS", "NIFTY=10,SENSEX=30,BANKNIFTY=30"))
	tgtPoints, tgtErr := parseTargetPoints(config.GetEnv("TG_DEFAULT_TARGET_POINTS", "NIFTY=10,SENSEX=25,BANKNIFTY=25"))
	defaultsErr := slErr
	if defaultsErr == nil {
		defaultsErr = tgtErr
	}
	return Config{
		RedisAddr:      config.GetEnv("REDIS_ADDR", "localhost:6379"),
		RedisPassword:  config.GetEnv("REDIS_PASSWORD", ""),
		APIID:          config.GetEnvInt("TG_API_ID", 0),
		APIHash:        config.GetEnv("TG_API_HASH", ""),
		Phone:          config.GetEnv("TG_PHONE", ""),
		SessionPath:    config.GetEnv("TG_SESSION_PATH", "data/tg.session"),
		SessionB64:     config.GetEnv("TG_SESSION_B64", ""),
		ChatIDs:        ids,
		MaxAge:         maxAge,
		LateExitMax:    envDuration("TG_LATE_EXIT_MAX", 5*time.Minute),
		CatchUp:        !strings.EqualFold(config.GetEnv("TG_CATCHUP", "on"), "off"),
		JournalPath:    config.GetEnv("TG_JOURNAL_PATH", "data/tgsignal.db"),
		MegaEmail:      config.GetEnv("MEGA_EMAIL", ""),
		MegaPassword:   config.GetEnv("MEGA_PASSWORD", ""),
		MegaRootDir:    config.GetEnv("MEGA_ROOT_DIR", "algo-archive"),
		LLM:            strings.EqualFold(config.GetEnv("TG_LLM", "off"), "on"),
		LLMBaseURL:     config.GetEnv("TG_LLM_BASE_URL", "https://api.groq.com/openai/v1"),
		LLMAPIKey:      config.GetEnv("TG_LLM_API_KEY", ""),
		LLMModel:       config.GetEnv("TG_LLM_MODEL", ""),
		LLMReason:      config.GetEnv("TG_LLM_REASONING", ""),
		LLMTPM:         config.GetEnvInt("TG_LLM_TPM", 8000),
		LLMRPM:         config.GetEnvInt("TG_LLM_RPM", 30),
		LLMWorkers:     config.GetEnvInt("TG_LLM_CONCURRENCY", 4),
		LLMTPD:         config.GetEnvInt("TG_LLM_TPD", 0),
		LLMNoiseDayPct: config.GetEnvInt("TG_LLM_NOISE_DAY_PCT", noiseDayPct),
		LLMCacheTTL:    10 * time.Minute,

		LLMExtra: loadLLMExtra(),
		LLMCtx: LLMEndpoint{
			Env:     "TG_LLM_CTX",
			BaseURL: config.GetEnv("TG_LLM_CTX_BASE_URL", ""),
			APIKey:  config.GetEnv("TG_LLM_CTX_API_KEY", ""),
			Model:   config.GetEnv("TG_LLM_CTX_MODEL", ""),
			TPM:     config.GetEnvInt("TG_LLM_CTX_TPM", 0),
			RPM:     config.GetEnvInt("TG_LLM_CTX_RPM", 0),
		},
		LLMCtxReason:    config.GetEnv("TG_LLM_CTX_REASONING", ""),
		LLMTargetMaxR:   int64(config.GetEnvInt("TG_LLM_TARGET_MAX_R", 6)),
		LLMHedgeAfter:   envDuration("TG_LLM_HEDGE_AFTER", 800*time.Millisecond),
		FragmentWindow:  envDuration("TG_FRAGMENT_WINDOW", 2*time.Minute),
		VisionBaseURL:   config.GetEnv("TG_VISION_BASE_URL", config.GetEnv("TG_LLM_BASE_URL", "https://api.groq.com/openai/v1")),
		VisionAPIKey:    config.GetEnv("TG_VISION_API_KEY", config.GetEnv("TG_LLM_API_KEY", "")),
		VisionModel:     config.GetEnv("TG_VISION_MODEL", ""),
		VisionMaxPerDay: config.GetEnvInt("TG_VISION_MAX_PER_DAY", 40),
		Learn:           !strings.EqualFold(config.GetEnv("TG_LEARN", "on"), "off"),
		LearnMinAgree:   max(config.GetEnvInt("TG_LEARN_MIN_AGREE", 5), 2),
		LearnMinDays:    max(config.GetEnvInt("TG_LEARN_MIN_DAYS", 2), 1),
		DefaultSLPct:    int64(config.GetEnvInt("TG_DEFAULT_SL_PCT", 0)),
		PollInterval:    envDuration("TG_POLL_INTERVAL", time.Second),
		PollIdle:        envDuration("TG_POLL_IDLE", 30*time.Second),
		PollCold:        envDuration("TG_POLL_COLD", 2*time.Second),
		PollRPS:         envFloat("TG_POLL_RPS", 8),

		DefaultSLPoints:     slPoints,
		DefaultTargetPoints: tgtPoints,
		defaultsErr:         defaultsErr,
	}
}

// Validate checks the service can connect and knows which chats to read.
func (c Config) Validate() error {
	if c.defaultsErr != nil {
		return fmt.Errorf("TG_DEFAULT_SL_POINTS / TG_DEFAULT_TARGET_POINTS: %w", c.defaultsErr)
	}
	switch {
	case c.APIID == 0 || c.APIHash == "":
		return fmt.Errorf("TG_API_ID and TG_API_HASH are required (my.telegram.org)")
	case c.SessionPath == "":
		return fmt.Errorf("TG_SESSION_PATH cannot be empty")
	case c.DefaultSLPct < 0 || c.DefaultSLPct >= 100:
		return fmt.Errorf("TG_DEFAULT_SL_PCT %d must be 0-99", c.DefaultSLPct)
	case c.LLM && (c.LLMAPIKey == "" || c.LLMModel == ""):
		return fmt.Errorf("TG_LLM=on needs TG_LLM_API_KEY and TG_LLM_MODEL")
	}
	for _, e := range c.LLMExtra {
		if e.APIKey == "" {
			return fmt.Errorf("%s_API_KEY is empty", e.Env)
		}
	}
	return nil
}

// LLMEndpoint is one extra LLM API or key.
type LLMEndpoint struct {
	Env     string // env prefix, e.g. TG_LLM_2
	BaseURL string // "" = TG_LLM_BASE_URL
	APIKey  string
	Model   string // "" = TG_LLM_MODEL
	TPM     int    // 0 = TG_LLM_TPM
	RPM     int    // 0 = TG_LLM_RPM
	TPD     int    // 0 = TG_LLM_TPD
}

// llmExtraMax is the highest TG_LLM_<n>_ prefix read.
const llmExtraMax = 9

// loadLLMExtra reads TG_LLM_FALLBACK_* then TG_LLM_2_* … TG_LLM_9_*; an
// endpoint with neither key nor base URL is skipped.
func loadLLMExtra() []LLMEndpoint {
	prefixes := []string{"TG_LLM_FALLBACK"}
	for n := 2; n <= llmExtraMax; n++ {
		prefixes = append(prefixes, fmt.Sprintf("TG_LLM_%d", n))
	}
	var out []LLMEndpoint
	for _, p := range prefixes {
		e := LLMEndpoint{
			Env:     p,
			BaseURL: config.GetEnv(p+"_BASE_URL", ""),
			APIKey:  config.GetEnv(p+"_API_KEY", ""),
			Model:   config.GetEnv(p+"_MODEL", ""),
			TPM:     config.GetEnvInt(p+"_TPM", 0),
			RPM:     config.GetEnvInt(p+"_RPM", 0),
			TPD:     config.GetEnvInt(p+"_TPD", 0),
		}
		if e.APIKey != "" || e.BaseURL != "" {
			out = append(out, e)
		}
	}
	return out
}

// ctxOn reports whether a fast trade-context model is configured.
func (c Config) ctxOn() bool { return c.LLM && c.LLMCtx.Model != "" }

// ctxEndpoint is the trade-context endpoint with blanks (key included)
// filled from the primary.
func (c Config) ctxEndpoint() LLMEndpoint {
	e := c.LLMCtx.withDefaults(c)
	if e.APIKey == "" {
		e.APIKey = c.LLMAPIKey
	}
	return e
}

// withDefaults fills an extra endpoint's blanks from the primary.
func (e LLMEndpoint) withDefaults(c Config) LLMEndpoint {
	if e.BaseURL == "" {
		e.BaseURL = c.LLMBaseURL
	}
	if e.Model == "" {
		e.Model = c.LLMModel
	}
	if e.TPM == 0 {
		e.TPM = c.LLMTPM
	}
	if e.RPM == 0 {
		e.RPM = c.LLMRPM
	}
	if e.TPD == 0 {
		e.TPD = c.LLMTPD
	}
	return e
}

// normalizeChatID turns a Bot API id ("-1001234567890", "-123") or a bare
// MTProto id into the bare id carried by message peers.
func normalizeChatID(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "-100")
	s = strings.TrimPrefix(s, "-")
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0
}

// SeedSession writes the session from SessionB64 when no session file
// exists. It reports whether it wrote one.
func (c Config) SeedSession() (bool, error) {
	if c.SessionB64 == "" {
		return false, nil
	}
	if _, err := os.Stat(c.SessionPath); err == nil {
		return false, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(c.SessionB64))
	if err != nil {
		return false, fmt.Errorf("TG_SESSION_B64: %w", err)
	}
	if !json.Valid(raw) {
		return false, fmt.Errorf("TG_SESSION_B64 is not a session file (tglogin -export)")
	}
	if err := os.MkdirAll(filepath.Dir(c.SessionPath), 0o700); err != nil {
		return false, err
	}
	return true, os.WriteFile(c.SessionPath, raw, 0o600)
}

// envDuration reads a duration: unset keeps def, "0" or "off" is 0, a
// bad value keeps def.
func envDuration(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(config.GetEnv(key, ""))
	switch strings.ToLower(v) {
	case "":
		return def
	case "0", "off":
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return def
	}
	return d
}

// Defaults are the stop and targets given to calls that leave them out.
func (c Config) Defaults() Defaults {
	return Defaults{SLPoints: c.DefaultSLPoints, SLPct: c.DefaultSLPct, TargetPoints: c.DefaultTargetPoints}
}

// envFloat reads a positive number, def when unset or bad.
func envFloat(key string, def float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(config.GetEnv(key, "")), 64)
	if err != nil || v <= 0 {
		return def
	}
	return v
}
