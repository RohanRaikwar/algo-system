package tgsignal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Gemini's OpenAI API lists models as "models/<id>".
func TestCheckModelGeminiPrefix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"object":"list","data":[{"id":"models/gemini-3.5-flash-lite"}]}`))
	}))
	defer srv.Close()
	if err := NewOpenAIReader(srv.URL, "k", "gemini-3.5-flash-lite", "").CheckModel(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := NewOpenAIReader(srv.URL, "k", "gemini-9", "").CheckModel(context.Background()); err == nil {
		t.Fatal("unknown model accepted")
	}
}

// An API that refuses the strict json_schema format: the read is retried
// in plain JSON mode (reply in a code fence), and later reads skip the
// strict request.
func TestReadStrictSchemaRefused(t *testing.T) {
	var mu sync.Mutex
	var formats []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ResponseFormat struct {
				Type string `json:"type"`
			} `json:"response_format"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		formats = append(formats, req.ResponseFormat.Type)
		mu.Unlock()
		if req.ResponseFormat.Type == "json_schema" {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":{"message":"Invalid JSON payload: unknown field response_format.json_schema.strict"}}`))
			return
		}
		content := "```json\n{\"kind\":\"noise\",\"action\":\"none\",\"confidence\":\"high\",\"reason\":\"chat\"}\n```"
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}, "finish_reason": "stop"}}})
		w.Write(b)
	}))
	defer srv.Close()
	r := NewOpenAIReader(srv.URL, "k", "gemini-3.5-flash-lite", "")
	for i := 0; i < 2; i++ {
		res, err := r.Read(context.Background(), "good morning all", "")
		if err != nil || res.Kind != "noise" {
			t.Fatalf("read %d: %+v %v", i, res, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(formats, ","); got != "json_schema,json_object,json_object" {
		t.Fatalf("formats %s", got)
	}
}
