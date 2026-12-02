package tgsignal

import "testing"

func TestQwen3DefaultsToNoReasoning(t *testing.T) {
	r := NewOpenAIReader("https://api.groq.com/openai/v1", "k", "qwen/qwen3.8-27b", "")
	if r.reasoning != "none" {
		t.Fatalf("reasoning = %q, want none", r.reasoning)
	}
	if got := r.maxTokens(false); got != llmMaxTokens {
		t.Fatalf("maxTokens = %d, want %d", got, llmMaxTokens)
	}
	if r := NewOpenAIReader("u", "k", "qwen/qwen3.8-27b", "default"); r.reasoning != "default" {
		t.Fatalf("explicit reasoning overridden: %q", r.reasoning)
	}
	if r := NewOpenAIReader("u", "k", "openai/gpt-oss-20b", ""); r.reasoning != "" {
		t.Fatalf("gpt-oss reasoning = %q, want empty", r.reasoning)
	}
}
