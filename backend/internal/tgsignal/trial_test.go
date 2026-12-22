package tgsignal

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"trading-systemv1/internal/llmconf"
)

// A test read uses the live prompt and returns time, tokens and reading.
func TestTryRead(t *testing.T) {
	good := `{"english":"","kind":"follow_up","underlying":"","strike":0,"option_type":"","trigger":"","sl":"","targets":[],"action":"exit","new_sl":"","about_call":true,"confidence":"high","timing":"today","reason":""}`
	var system, user string
	replies := []string{good}
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Messages []struct{ Content string } }
		json.NewDecoder(r.Body).Decode(&in)
		system, user = in.Messages[0].Content, in.Messages[1].Content
		if status != http.StatusOK {
			w.WriteHeader(status)
			fmt.Fprintf(w, "Please try again in 14m24s. %s", r.Header.Get("Authorization"))
			return
		}
		reply := replies[0]
		if len(replies) > 1 {
			replies = replies[1:]
		}
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"content": reply}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 1000, "completion_tokens": 50, "total_tokens": 1050}})
	}))
	defer srv.Close()
	c := llmconf.Company{Name: "x", URL: srv.URL, Model: "m", Key: "sk-secret-123456"}
	try := func(text string, onCall bool) (Trial, error) {
		return tryRead(context.Background(), srv.Client(), c, text, onCall)
	}

	got, err := try("niklo", true)
	if err != nil || got.MS <= 0 || got.TokensIn != 1000 || got.TokensOut != 50 || got.Tokens != 1050 || got.Reading.Action != "exit" {
		t.Fatalf("%+v %v", got, err)
	}
	if system != llmContextPrompt || !strings.Contains(user, "SENSEX 85000 CE") || !strings.HasSuffix(user, "New message:\nniklo") {
		t.Fatalf("not the live context prompt: %q", user)
	}
	if _, err := try("", false); err != nil || system != llmCallPrompt || !strings.Contains(user, TrialCall) {
		t.Fatalf("sample call: %v %q", err, user)
	}

	replies = []string{"sorry", good} // asked twice: both cost tokens
	if got, err := try("niklo", true); err != nil || got.Tokens != 2100 || got.TokensIn != 2000 {
		t.Fatalf("%+v %v", got, err)
	}
	replies = []string{"sorry"}
	if got, err := try("niklo", true); err == nil || !strings.Contains(err.Error(), "not with the JSON") || got.Tokens != 2100 || got.Reading != nil {
		t.Fatalf("%+v %v", got, err)
	}
	for st, want := range map[int]string{401: "key refused", 429: "free again in 14m24s", 404: "model not found", 500: "HTTP 500"} {
		status = st
		if _, err := try("niklo", true); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%d: %v", st, err)
		}
	}
}
