package tgsignal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"trading-systemv1/internal/llmconf"
)

// TrialCall is the call a test read uses when no message is given.
const TrialCall = "BUY SENSEX 85000 CE ABOVE 320 SL 290 TGT 360/400"

// trialCtx is the open call a test message can be about, as
// contexts.prompt writes it.
const trialCtx = ctxHeader + `
Call 10:15 (msg 1): BUY SENSEX 85000 CE above 320.00 SL 290.00 targets 360.00,400.00
Our state: bought, position open
Caller price posts: 325.00 … 341.00 (4 posts)
The new message replies to this call's thread.`

// Trial is one test read: how long it took, the tokens it used and what the
// model read.
type Trial struct {
	MS        int64      `json:"ms,omitempty"`
	TokensIn  int        `json:"tokens_in,omitempty"`
	TokensOut int        `json:"tokens_out,omitempty"`
	Tokens    int        `json:"tokens,omitempty"`
	Reading   *LLMResult `json:"reading,omitempty"`
	// Note: the company did not take the Thinking setting; what is used.
	Note string `json:"note,omitempty"`
}

// TryRead lets a company read one message exactly as live reads do (prompt,
// schema, JSON retry) for the dashboard's Test models. It only asks the
// company: nothing is queued, published, stored or traded.
func TryRead(ctx context.Context, c llmconf.Company, text string, onCall bool) (Trial, error) {
	client := llmconf.Client(20 * time.Second)
	defer client.CloseIdleConnections()
	return tryRead(ctx, client, c, text, onCall)
}

func tryRead(ctx context.Context, client *http.Client, c llmconf.Company, text string, onCall bool) (Trial, error) {
	if text = strings.TrimSpace(text); text == "" {
		text = TrialCall
	}
	about := ""
	if onCall {
		about = trialCtx
	}
	r := NewOpenAIReader(c.URL, c.Key, c.Model, c.Reasoning)
	r.client = client
	start := time.Now()
	res, err := r.Read(ctx, text, about)
	t := Trial{MS: max(time.Since(start).Milliseconds(), 1), TokensIn: res.Usage.Prompt, TokensOut: res.Usage.Completion, Tokens: res.Usage.Total}
	if err != nil {
		return t, trialErr(err, c.Key)
	}
	t.Reading = &res
	switch used := r.effort(); {
	case used == r.reasoning:
	case used == "low":
		t.Note = "this model cannot stop thinking: Low is used"
	case c.Reasoning != "":
		t.Note = "this model has no Thinking setting: left out"
	}
	return t, nil
}

// trialErr is a failed test read in plain words.
func trialErr(err error, key string) error {
	var re *rateError
	switch {
	case errors.As(err, &re) && re.limited:
		text := llmconf.StatusText(http.StatusTooManyRequests)
		if wait := max(re.stated, re.dayWait); wait > 0 {
			text += fmt.Sprintf(", free again in %s", wait.Round(time.Second))
		}
		return errors.New(text)
	case errors.As(err, &re) && re.refused != "":
		return errors.New(re.refused)
	case errors.Is(err, errTruncated):
		return errors.New("its answer was cut off, it thinks too long for our short messages: choose another model")
	case isBadReply(err):
		return errors.New("it answered, but not with the JSON we need: choose another model")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("no answer in time")
	}
	return errors.New(clip(strings.Join(strings.Fields(llmconf.Redact(err.Error(), key)), " "), 200))
}
