// Package llmconf is the LLM companies the dashboard manages: address, key,
// model and limits. They are stored in MEGA only (never in Redis or the
// env); the gateway writes them, llmreader and tgsignal read them.
package llmconf

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"strings"
	"unicode"
)

// FileName is the state file in MEGA.
const FileName = "tgsignal-llm.json"

// Limits of the settings.
const (
	MaxCompanies   = 9
	MaxRestMin     = 24 * 60
	DefaultRestMin = 15
	maxLimit       = 1_000_000_000
)

// Limits used where the dashboard leaves them empty.
const (
	DefaultRPM = 30
	DefaultTPM = 8000
)

// Config is the whole file. It holds the keys: never log it, publish it or
// send it to a browser (View does).
type Config struct {
	// Version grows with every save; readers look for a newer one.
	Version int64 `json:"version"`
	// On: the LLM reads messages. Off = built-in rules only.
	On bool `json:"on"`
	// RestMin: minutes a company rests after a rate limit error that does
	// not say how long to wait.
	RestMin   int       `json:"rest_min"`
	Companies []Company `json:"companies"`
}

// Company is one LLM API account.
type Company struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	URL   string `json:"url"`
	Model string `json:"model"`
	Key   string `json:"key,omitempty"`
	// KeyFrom is only sent by the browser: the id of a saved company of the
	// same address whose key a new one takes. Never saved.
	KeyFrom string `json:"key_from,omitempty"`
	// Reasoning is reasoning_effort: "" = automatic, none, low.
	Reasoning string `json:"reasoning,omitempty"`
	// Requests and tokens per minute and per day. 0 = not set: the
	// defaults per minute, learnt from the company's answers per day.
	RPM int `json:"rpm,omitempty"`
	TPM int `json:"tpm,omitempty"`
	RPD int `json:"rpd,omitempty"`
	TPD int `json:"tpd,omitempty"`
	// Off: kept, but not asked.
	Off bool `json:"off,omitempty"`
}

// String hides the key from logs.
func (c Company) String() string   { return c.Name + " " + c.Model }
func (c Company) GoString() string { return c.String() }

// CompanyView is a company as the browser sees it: no key.
type CompanyView struct {
	Company
	HasKey bool `json:"has_key"`
	// KeyLast4 are the key's last characters, to tell keys apart.
	KeyLast4 string `json:"key_last4,omitempty"`
}

// View is Config without the keys.
type View struct {
	Version   int64         `json:"version"`
	On        bool          `json:"on"`
	RestMin   int           `json:"rest_min"`
	Companies []CompanyView `json:"companies"`
}

// View returns what the browser may see.
func (c Config) View() View {
	v := View{Version: c.Version, On: c.On, RestMin: c.RestMin, Companies: []CompanyView{}}
	for _, co := range c.Companies {
		cv := CompanyView{Company: co, HasKey: co.Key != ""}
		if len(co.Key) >= 16 { // of a short key, four characters say too much
			cv.KeyLast4 = co.Key[len(co.Key)-4:]
		}
		cv.Key = ""
		v.Companies = append(v.Companies, cv)
	}
	return v
}

// Parse reads the file; empty = nothing saved yet. Errors never quote it.
func Parse(raw []byte) (Config, error) {
	c := Config{On: true, RestMin: DefaultRestMin, Companies: []Company{}}
	if len(raw) == 0 {
		return c, nil
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, fmt.Errorf("LLM settings file is not readable")
	}
	return c, nil
}

// Merge is the settings after the browser sent in: checked, with the saved
// key where in has none. A key stays with its address, so a saved key can
// never be sent to another server.
func Merge(old, in Config) (Config, error) {
	out := Config{Version: old.Version, On: in.On, RestMin: in.RestMin, Companies: []Company{}}
	if in.RestMin < 0 || in.RestMin > MaxRestMin {
		return out, fmt.Errorf("rest time must be 0 to %d minutes", MaxRestMin)
	}
	if len(in.Companies) > MaxCompanies {
		return out, fmt.Errorf("at most %d companies", MaxCompanies)
	}
	ids, names, same := map[string]bool{}, map[string]bool{}, map[string]string{}
	for _, c := range in.Companies {
		c, err := MergeCompany(old, c)
		if err != nil {
			return out, err
		}
		if ids[c.ID] {
			return out, fmt.Errorf("%s: listed twice", c.Name)
		}
		if n := strings.ToLower(c.Name); names[n] {
			return out, fmt.Errorf("two companies are named %s", c.Name)
		} else {
			names[n] = true
		}
		ids[c.ID] = true
		if other, ok := same[c.Identity()]; ok {
			return out, fmt.Errorf("%s and %s have the same key and model", other, c.Name)
		}
		same[c.Identity()] = c.Name
		out.Companies = append(out.Companies, c)
	}
	return out, nil
}

// MergeCompany checks one company and fills in its saved key.
func MergeCompany(old Config, c Company) (Company, error) {
	c.Name, c.Model, c.Key = strings.TrimSpace(c.Name), strings.TrimSpace(c.Model), strings.TrimSpace(c.Key)
	if c.Name == "" || len(c.Name) > 40 || !printable(c.Name) {
		return c, fmt.Errorf("a company needs a name (up to 40 characters)")
	}
	if c.Model == "" || len(c.Model) > 120 || !printable(c.Model) || strings.ContainsAny(c.Model, " \t") {
		return c, fmt.Errorf("%s: enter the model name", c.Name)
	}
	switch c.Reasoning {
	case "", "none", "low":
	default:
		return c, fmt.Errorf("%s: thinking must be automatic, none or low", c.Name)
	}
	for _, n := range []int{c.RPM, c.TPM, c.RPD, c.TPD} {
		if n < 0 || n > maxLimit {
			return c, fmt.Errorf("%s: a limit must be a positive number, or empty", c.Name)
		}
	}
	return WithKey(old, c)
}

// WithKey checks a company's address and fills in its saved key: its own,
// or the one of KeyFrom. A saved key only ever goes to its own address.
func WithKey(old Config, c Company) (Company, error) {
	if c.Name = strings.TrimSpace(c.Name); c.Name == "" {
		c.Name = "company"
	}
	c.Key = strings.TrimSpace(c.Key)
	var err error
	if c.URL, err = cleanURL(c.URL); err != nil {
		return c, fmt.Errorf("%s: %w", c.Name, err)
	}
	find := func(id string) *Company {
		for i := range old.Companies {
			if id != "" && old.Companies[i].ID == id {
				return &old.Companies[i]
			}
		}
		return nil
	}
	saved := find(c.ID)
	if saved == nil {
		c.ID = newID()
		saved = find(c.KeyFrom)
	}
	c.KeyFrom = ""
	if c.Key == "" {
		if saved == nil {
			return c, fmt.Errorf("%s: enter the key", c.Name)
		}
		if saved.URL != c.URL {
			return c, fmt.Errorf("%s: the address changed, enter the key again", c.Name)
		}
		c.Key = saved.Key
	}
	if len(c.Key) > 512 || !printable(c.Key) || strings.ContainsAny(c.Key, " \t") {
		return c, fmt.Errorf("%s: the key has characters a key cannot have", c.Name)
	}
	return c, nil
}

// Identity is one account's model: what a company counts limits for.
func (c Company) Identity() string { return c.URL + "\n" + c.Model + "\n" + c.Reasoning + "\n" + c.Key }

func printable(s string) bool {
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// cleanURL checks an API base URL: https and a public host. The connection
// itself is checked again by Client, on the address the name resolves to.
func cleanURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "", fmt.Errorf("enter the API address, e.g. https://api.example.com/v1")
	}
	if u.Scheme != "https" && !allowLocal {
		return "", fmt.Errorf("the API address must start with https://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || len(raw) > 300 {
		return "", fmt.Errorf("the API address must be plain, like https://api.example.com/v1")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	ip, ipErr := netip.ParseAddr(host)
	local := host == "localhost" || !strings.Contains(host, ".")
	for _, suffix := range []string{".localhost", ".local", ".internal", ".lan"} {
		local = local || strings.HasSuffix(host, suffix)
	}
	if ipErr == nil {
		local = !publicIP(ip)
	}
	if local && !allowLocal {
		return "", fmt.Errorf("the API address must be a public one")
	}
	u.Host = strings.ToLower(u.Host)
	path := strings.TrimRight(u.Path, "/")
	path = strings.TrimSuffix(path, "/chat/completions") // the full endpoint pasted
	return u.Scheme + "://" + u.Host + path, nil
}
