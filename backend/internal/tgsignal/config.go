package tgsignal

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

	// The LLM companies, their keys and limits, the on/off switch and the
	// rest time come from the dashboard (llmconf, in MEGA), never from the
	// env. LLMWorkers is how many reads run at once (TG_LLM_CONCURRENCY).
	// LLMNoiseDayPct: noise reads skip a company past this share of its
	// tokens per day (TG_LLM_NOISE_DAY_PCT, 80, 0 = no gate).
	LLMWorkers, LLMNoiseDayPct int
	// LLMCacheTTL reuses the reading of an identical prompt (same text,
	// same context) this long; 0 = off.
	LLMCacheTTL time.Duration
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
	// LLMVerifyMax is how long a call (buy on price) or the caller's
	// confirmation waits for the LLM's check of the call
	// (TG_LLM_VERIFY_MAX, default 3s; 0 = until the LLM answers or gives
	// up). After it the regex read stands, as in an LLM outage; a late
	// disagreement still cancels a call not confirmed or bought.
	LLMVerifyMax time.Duration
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
		LLMWorkers:     config.GetEnvInt("TG_LLM_CONCURRENCY", 4),
		LLMNoiseDayPct: config.GetEnvInt("TG_LLM_NOISE_DAY_PCT", noiseDayPct),
		LLMCacheTTL:    10 * time.Minute,

		LLMTargetMaxR:  int64(config.GetEnvInt("TG_LLM_TARGET_MAX_R", 6)),
		LLMHedgeAfter:  envDuration("TG_LLM_HEDGE_AFTER", 800*time.Millisecond),
		LLMVerifyMax:   envDuration("TG_LLM_VERIFY_MAX", 3*time.Second),
		FragmentWindow: envDuration("TG_FRAGMENT_WINDOW", 2*time.Minute),
		Learn:          !strings.EqualFold(config.GetEnv("TG_LEARN", "on"), "off"),
		LearnMinAgree:  max(config.GetEnvInt("TG_LEARN_MIN_AGREE", 5), 2),
		LearnMinDays:   max(config.GetEnvInt("TG_LEARN_MIN_DAYS", 2), 1),
		DefaultSLPct:   int64(config.GetEnvInt("TG_DEFAULT_SL_PCT", 0)),
		PollInterval:   envDuration("TG_POLL_INTERVAL", time.Second),
		PollIdle:       envDuration("TG_POLL_IDLE", 30*time.Second),
		PollCold:       envDuration("TG_POLL_COLD", 2*time.Second),
		PollRPS:        envFloat("TG_POLL_RPS", 8),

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
	}
	return nil
}

// oldLLMEnv are the env settings the dashboard replaced. They do nothing.
var oldLLMEnv = regexp.MustCompile(`^TG_LLM(_SERVICE|_REST|(_CTX|_FALLBACK|_[2-9])?_(BASE_URL|API_KEY|MODEL|REASONING|TPM|RPM|TPD|RPD))?$`)

// unusedLLMEnv names the old LLM settings still in environ (KEY=value).
func unusedLLMEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		if name, _, _ := strings.Cut(kv, "="); oldLLMEnv.MatchString(name) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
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
