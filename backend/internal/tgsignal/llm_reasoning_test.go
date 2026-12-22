package tgsignal

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"trading-systemv1/internal/llmconf"
)

// Automatic asks every model not to think.
func TestAutomaticAsksForNoThinking(t *testing.T) {
	for _, model := range []string{"qwen/qwen3.8-27b", "deepseek/deepseek-v4-pro", "openai/gpt-oss-20b"} {
		if r := NewOpenAIReader("u", "k", model, ""); r.reasoning != "none" || r.maxTokens() != llmMaxTokens {
			t.Fatalf("%s: %q, %d tokens", model, r.reasoning, r.maxTokens())
		}
	}
	if r := NewOpenAIReader("u", "k", "qwen/qwen3.8-27b", "low"); r.reasoning != "low" || r.maxTokens() != llmMaxTokensReasoning {
		t.Fatalf("setting overridden: %q", r.reasoning)
	}
}

// A request the API refuses for another reason keeps the setting and gives
// the API's own error.
func TestOtherRefusalKeepsThinking(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(400)
		w.Write([]byte("message blocked"))
	}))
	defer srv.Close()
	r := NewOpenAIReader(srv.URL, "key-1", "m", "")
	if _, err := r.Read(context.Background(), "hi", ""); err == nil || !strings.HasPrefix(err.Error(), "HTTP 400: message blocked") || r.effort() != "none" || n != 3 {
		t.Fatalf("%v, effort %q, %d requests", err, r.effort(), n)
	}
	r.answered.Store(true) // it answered before: the setting is fine
	if _, err := r.Read(context.Background(), "hi", ""); err == nil || n != 4 {
		t.Fatalf("%v, %d requests", err, n)
	}
}

// Whatever Thinking is set to, a model that must think and an API without
// the setting are read: the refused setting is changed once and remembered.
func TestRefusedThinkingIsChanged(t *testing.T) {
	const mustThink = `{"error":{"message":"Reasoning is mandatory for this endpoint and cannot be disabled.","code":400}}`
	const unknown = `{"error":{"message":"Unrecognized request argument: reasoning_effort"}}`
	for _, c := range []struct {
		name, set string
		refuses   map[string]string // effort sent: the API's answer
		status    int
		sent      string // efforts of two reads
		note      string
	}{
		{"must think, automatic", "", map[string]string{"none": mustThink}, 400, "none low low", "Low is used"},
		{"must think, none", "none", map[string]string{"none": mustThink}, 400, "none low low", "Low is used"},
		{"must think, low", "low", map[string]string{"none": mustThink}, 400, "low low", ""},
		{"no such setting, automatic", "", map[string]string{"none": unknown, "low": unknown}, 422, "none low - -", ""},
		{"no such setting, low", "low", map[string]string{"none": unknown, "low": unknown}, 422, "low - -", "left out"},
		{"thinking mode only", "", map[string]string{"none": `{"error":{"message":"This model only works in thinking mode."}}`}, 400, "none low low", "Low is used"},
		{"unclear refusal", "", map[string]string{"none": `{"error":"invalid argument"}`}, 400, "none low low", "Low is used"},
		{"all fine", "", nil, 400, "none none", ""},
	} {
		var sent []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Effort string `json:"reasoning_effort"`
				Max    int    `json:"max_tokens"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			sent = append(sent, cmp.Or(in.Effort, "-"))
			if body := c.refuses[in.Effort]; body != "" {
				w.WriteHeader(c.status)
				w.Write([]byte(body))
				return
			}
			if c.note == "Low is used" && in.Max != llmMaxTokensThinking {
				t.Errorf("%s: %d tokens leave no room to think", c.name, in.Max)
			}
			w.Write([]byte(`{"choices":[{"message":{"content":"{\"kind\":\"noise\",\"action\":\"none\",\"confidence\":\"high\"}"}}]}`))
		}))
		r := NewOpenAIReader(srv.URL, "k", "qwen/qwen3.8-max-prime", c.set)
		for range 2 {
			if res, err := r.Read(context.Background(), "hi", ""); err != nil || res.Kind != "noise" {
				t.Errorf("%s: %+v %v", c.name, res, err)
			}
		}
		if got := strings.Join(sent, " "); got != c.sent {
			t.Errorf("%s: sent %s, want %s", c.name, got, c.sent)
		}
		trial, err := tryRead(context.Background(), srv.Client(), llmconf.Company{URL: srv.URL, Key: "k", Model: r.model, Reasoning: c.set}, "hi", false)
		if err != nil || !strings.Contains(trial.Note, c.note) || (c.note == "") != (trial.Note == "") {
			t.Errorf("%s: note %q %v", c.name, trial.Note, err)
		}
		srv.Close()
	}
}
