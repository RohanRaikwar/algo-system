package llmconf

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

const key = "sk-secret-0123456789-WXYZ"

func one(mod func(*Company)) Config {
	c := Company{Name: "Cerebras", URL: "https://api.cerebras.ai/v1/", Model: "qwen", Key: key}
	if mod != nil {
		mod(&c)
	}
	return Config{On: true, RestMin: 15, Companies: []Company{c}}
}

func TestMergeKeepsKeyWithItsAddress(t *testing.T) {
	saved, err := Merge(Config{}, one(nil))
	if err != nil || saved.Companies[0].URL != "https://api.cerebras.ai/v1" || saved.Companies[0].ID == "" {
		t.Fatalf("%v %v", saved, err)
	}
	id := saved.Companies[0].ID
	// No key: the saved one stays.
	got, err := Merge(saved, one(func(c *Company) { c.ID, c.Key, c.RPD = id, "", 100 }))
	if err != nil || got.Companies[0].Key != key || got.Companies[0].RPD != 100 || got.Companies[0].ID != id {
		t.Fatalf("%v %v", got, err)
	}
	// Another address needs the key again.
	if _, err := Merge(saved, one(func(c *Company) { c.ID, c.Key, c.URL = id, "", "https://evil.example.com/v1" })); err == nil || !strings.Contains(err.Error(), "key again") {
		t.Fatalf("saved key went to another address: %v", err)
	}
	// An id we do not know gets no key.
	if _, err := Merge(saved, one(func(c *Company) { c.ID, c.Key = "made-up", "" })); err == nil {
		t.Fatal("unknown id accepted without a key")
	}
}

func TestMergeRefuses(t *testing.T) {
	for name, mod := range map[string]func(*Company){
		"http":           func(c *Company) { c.URL = "http://api.cerebras.ai/v1" },
		"localhost":      func(c *Company) { c.URL = "https://localhost/v1" },
		"one word host":  func(c *Company) { c.URL = "https://redis/v1" },
		"internal":       func(c *Company) { c.URL = "https://metadata.google.internal/v1" },
		"loopback":       func(c *Company) { c.URL = "https://127.0.0.1/v1" },
		"private":        func(c *Company) { c.URL = "https://10.0.0.5/v1" },
		"link local":     func(c *Company) { c.URL = "https://169.254.169.254/v1" },
		"v6 loopback":    func(c *Company) { c.URL = "https://[::1]/v1" },
		"mapped private": func(c *Company) { c.URL = "https://[::ffff:10.0.0.5]/v1" },
		"user info":      func(c *Company) { c.URL = "https://a:b@api.cerebras.ai/v1" },
		"query":          func(c *Company) { c.URL = "https://api.cerebras.ai/v1?x=1" },
		"no name":        func(c *Company) { c.Name = " " },
		"no model":       func(c *Company) { c.Model = "" },
		"no key":         func(c *Company) { c.Key = "" },
		"header in key":  func(c *Company) { c.Key = "a\r\nX: y" },
		"negative limit": func(c *Company) { c.RPM = -1 },
		"thinking":       func(c *Company) { c.Reasoning = "huge" },
	} {
		if _, err := Merge(Config{}, one(mod)); err == nil {
			t.Errorf("%s accepted", name)
		} else if strings.Contains(err.Error(), key) {
			t.Errorf("%s: the error holds the key", name)
		}
	}
	two := one(nil)
	two.Companies = append(two.Companies, two.Companies[0])
	two.Companies[1].Name = "Other"
	if _, err := Merge(Config{}, two); err == nil {
		t.Error("the same key twice accepted")
	}
	many := Config{}
	for i := range MaxCompanies + 1 {
		c := one(func(c *Company) { c.Name, c.Key = fmt.Sprint("c", i), fmt.Sprint(key, i) }).Companies[0]
		many.Companies = append(many.Companies, c)
	}
	if _, err := Merge(Config{}, many); err == nil {
		t.Error("ten companies accepted")
	}
}

func TestViewAndPrintHideKey(t *testing.T) {
	c, _ := Merge(Config{}, one(nil))
	b, _ := json.Marshal(c.View())
	all := string(b) + fmt.Sprintf("%v %+v %#v %s", c, c, c.Companies, c.Companies[0])
	if strings.Contains(all, key) || strings.Contains(all, "secret") {
		t.Fatalf("key shown: %s", all)
	}
	if v := c.View().Companies[0]; !v.HasKey || v.KeyLast4 != "WXYZ" {
		t.Fatalf("%+v", v)
	}
	c.Companies[0].Key = "short"
	if v := c.View().Companies[0]; v.KeyLast4 != "" {
		t.Fatal("part of a short key shown")
	}
	if _, err := Parse([]byte(`{"companies":[{"key":"` + key + `",]}`)); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("parse error %v", err)
	}
}

func TestPublicIP(t *testing.T) {
	for ip, want := range map[string]bool{"8.8.8.8": true, "2606:4700::1111": true, "127.0.0.1": false, "10.1.2.3": false, "172.17.0.1": false,
		"192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "64:ff9b::7f00:1": false} {
		if got := publicIP(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s: %v", ip, got)
		}
	}
}

// The client refuses a local address even when a public name resolves to it.
func TestClientRefusesLocal(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	if _, err := Client(time.Second).Get(srv.URL); err == nil || hit {
		t.Fatalf("local address reached: %v", err)
	}
}

// The key goes to the address shown, never on to another one.
func TestClientFollowsNoRedirect(t *testing.T) {
	allowLocal = true
	defer func() { allowLocal = false }()
	elsewhere := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere = true }))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer srv.Close()
	if _, err := Models(context.Background(), Client(time.Second), srv.URL, key); err == nil || !strings.Contains(err.Error(), "HTTP 307") || elsewhere {
		t.Fatalf("%v, elsewhere %v", err, elsewhere)
	}
}

func TestModels(t *testing.T) {
	status, body := http.StatusOK, `{"data":[{"id":"models/z"},{"id":"a/b"},{"id":"a/b"},{"id":""}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		fmt.Fprint(w, strings.ReplaceAll(body, "KEY", strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	}))
	defer srv.Close()
	ctx := context.Background()
	if got, err := Models(ctx, srv.Client(), srv.URL, key); err != nil || strings.Join(got, " ") != "a/b z" {
		t.Fatalf("%v %v", got, err)
	}
	for _, m := range []string{"z", "models/z"} {
		if err := CheckModel(ctx, srv.Client(), srv.URL, key, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckModel(ctx, srv.Client(), srv.URL, key, "other"); err == nil || !strings.Contains(err.Error(), "a/b, z") {
		t.Fatalf("%v", err)
	}
	for st, want := range map[int]string{401: "key refused", 402: "no credit", 429: "limit reached", 500: "HTTP 500"} {
		status, body = st, `{"error":"bad key KEY"}`
		if _, err := Models(ctx, srv.Client(), srv.URL, key); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), key) {
			t.Fatalf("%d: %v", st, err)
		}
	}
	status, body = 200, "<html>"
	if _, err := Models(ctx, srv.Client(), srv.URL, key); err == nil || !strings.Contains(err.Error(), "not readable") {
		t.Fatalf("%v", err)
	}
}

// A list anyone can read proves nothing about the key.
func TestCheckKey(t *testing.T) {
	noKey := http.StatusUnauthorized
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "":
			w.WriteHeader(noKey)
		case "Bearer " + key:
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
		fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
	}))
	defer srv.Close()
	for status, want := range map[int]bool{401: true, 403: true, 400: true, 200: false, 429: false, 500: false} {
		noKey = status
		if models, proven, err := CheckKey(context.Background(), srv.Client(), srv.URL, key); err != nil || len(models) != 1 || proven != want {
			t.Errorf("no key answered %d: %v %v %v", status, models, proven, err)
		}
	}
	if _, proven, err := CheckKey(context.Background(), srv.Client(), srv.URL, "wrong"); err == nil || proven {
		t.Fatalf("wrong key: %v %v", proven, err)
	}
}

// A second model of a saved company takes its key, at its address only.
func TestKeyFrom(t *testing.T) {
	saved, err := Merge(Config{}, one(nil))
	if err != nil {
		t.Fatal(err)
	}
	first := saved.Companies[0]
	add := func(mod func(*Company)) (Config, error) {
		c := Company{Name: "Second", URL: first.URL, Model: "other", KeyFrom: first.ID}
		if mod != nil {
			mod(&c)
		}
		return Merge(saved, Config{RestMin: 15, Companies: []Company{{ID: first.ID, Name: first.Name, URL: first.URL, Model: first.Model}, c}})
	}
	got, err := add(nil)
	if err != nil || got.Companies[1].Key != key || got.Companies[1].KeyFrom != "" || got.Companies[1].ID == first.ID {
		t.Fatalf("%v", err)
	}
	for name, mod := range map[string]func(*Company){
		"another address": func(c *Company) { c.URL = "https://evil.example.com/v1" },
		"unknown company": func(c *Company) { c.KeyFrom = "nobody" },
		"same model":      func(c *Company) { c.Model = first.Model },
	} {
		if _, err := add(mod); err == nil || strings.Contains(err.Error(), key) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
