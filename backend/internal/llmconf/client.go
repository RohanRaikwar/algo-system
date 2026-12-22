package llmconf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"
)

// allowLocal lets local fakes stand in for a company. Only tests and
// binaries built with -tags llmfake set it; no setting does.
var allowLocal = false

var cgnat, nat64 = netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("64:ff9b::/96")

// publicIP reports an address on the internet, not this machine or its network.
func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !cgnat.Contains(ip) && !nat64.Contains(ip)
}

// Client is the HTTP client for a company's API: public addresses only,
// whatever the name resolves to, and no redirects, so the key goes to the
// address the dashboard shows and nowhere else.
func Client(timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if !allowLocal && !publicIP(ap.Addr()) {
				return errors.New("the address is not a public one")
			}
			return nil
		}}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{DialContext: d.DialContext, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 4,
			IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 5 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Redact removes key from a company's answer before it is shown or logged.
func Redact(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "[key]")
}

// Effort is the reasoning_effort to send for a model. One that reasons
// before answering unless told not to (Qwen3) gets "none" when nothing is
// set: its hidden thinking eats the small reply cap and the JSON is cut.
func Effort(model, reasoning string) string {
	if reasoning == "" && strings.Contains(strings.ToLower(model), "qwen3") {
		return "none"
	}
	return reasoning
}

// StatusText names a refused request in plain words, "" when it is none.
func StatusText(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("key refused (HTTP %d)", status)
	case http.StatusPaymentRequired:
		return "no credit left (HTTP 402)"
	case http.StatusNotFound:
		return "address or model not found (HTTP 404)"
	case http.StatusTooManyRequests:
		return "limit reached (HTTP 429)"
	}
	return ""
}

func statusErr(resp *http.Response, key string) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	text := StatusText(resp.StatusCode)
	if text == "" {
		text = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	body := strings.Join(strings.Fields(Redact(string(b), key)), " ")
	if r := []rune(body); len(r) > 200 {
		body = string(r[:200]) + "…"
	}
	if body == "" {
		return errors.New(text)
	}
	return fmt.Errorf("%s: %s", text, body)
}

// Models asks the API which models it serves, sorted by name. Gemini's
// "models/" prefix is left out: its chat address takes both.
func Models(ctx context.Context, client *http.Client, baseURL, key string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusErr(resp, key)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&list); err != nil {
		return nil, errors.New("the model list is not readable: is this an OpenAI-compatible address?")
	}
	ids := make([]string, 0, len(list.Data))
	for _, m := range list.Data {
		if id := strings.TrimPrefix(m.ID, "models/"); id != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// CheckKey asks for the models with key, and says whether that proves the
// key: some companies show their list to anyone, so it does only when the
// same request without a key is refused. It uses no tokens.
func CheckKey(ctx context.Context, client *http.Client, baseURL, key string) (models []string, proven bool, err error) {
	if models, err = Models(ctx, client, baseURL, key); err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/models", nil)
	if err != nil {
		return models, false, nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return models, false, nil
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return models, true, nil
	}
	return models, false, nil
}

// CheckModel asks the API's model list for model.
func CheckModel(ctx context.Context, client *http.Client, baseURL, key, model string) error {
	ids, err := Models(ctx, client, baseURL, key)
	if err != nil {
		return err
	}
	if slices.Contains(ids, strings.TrimPrefix(model, "models/")) {
		return nil
	}
	more := ""
	if len(ids) > 40 {
		ids, more = ids[:40], fmt.Sprintf(" and %d more", len(ids)-40)
	}
	return fmt.Errorf("model %q not served; available: %s%s", model, strings.Join(ids, ", "), more)
}
