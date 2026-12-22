package tgsignal

import (
	"errors"
	"time"
)

// What tgsignal and the llmreader service send each other over Redis
// pub/sub (model.LLMReadChannel, LLMReplyChannel, LLMStatusChannel).

// llmRequest is one read.
type llmRequest struct {
	ID       string    `json:"id"`
	Prio     llmPrio   `json:"prio"`
	Text     string    `json:"text"`
	Ctx      string    `json:"ctx,omitempty"`
	Deadline time.Time `json:"deadline"`
}

// llmReply answers one request.
type llmReply struct {
	ID    string    `json:"id"`
	Res   LLMResult `json:"res"`
	Usage Usage     `json:"usage"` // LLMResult leaves it out
	Code  string    `json:"code,omitempty"`
	Err   string    `json:"err,omitempty"`
}

// llmFrame is the service's sign of life, every llmFrameEvery: the reads it
// has not answered yet, and its queue for the dashboard.
type llmFrame struct {
	Open  []string      `json:"open"`
	Stats llmQueueStats `json:"stats"`
}

const (
	llmFrameEvery = 500 * time.Millisecond
	// llmFrameLost: without a frame for this long the service is down.
	llmFrameLost = 2 * time.Second
)

// Errors the callers tell apart keep their identity over the wire.
var llmErrCodes = map[string]error{"stale": ErrLLMStale, "day_saved": ErrLLMDaySaved, "no_quota": ErrLLMNoQuota}

func newReply(id string, res LLMResult, err error) llmReply {
	rep := llmReply{ID: id, Res: res, Usage: res.Usage}
	if err != nil {
		rep.Err = err.Error()
		for code, e := range llmErrCodes {
			if errors.Is(err, e) {
				rep.Code = code
			}
		}
	}
	return rep
}

func (r llmReply) result() (LLMResult, error) {
	r.Res.Usage = r.Usage
	if e, ok := llmErrCodes[r.Code]; ok {
		return r.Res, e
	}
	if r.Err != "" {
		return r.Res, errors.New(r.Err)
	}
	return r.Res, nil
}
