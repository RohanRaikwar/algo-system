package model

import "encoding/json"

// TGEventVersion is the version of TGEvent this code writes and reads.
const TGEventVersion = 1

// Types of a TGEvent.
const (
	TGEventCall     = "call"      // Data is a TGSignal
	TGEventFollowUp = "follow_up" // Data is a TGFollowUp
)

// TGEvent is one entry of TGEventStream: a call or a follow-up.
type TGEvent struct {
	V    int             `json:"v"`
	Type string          `json:"type"`
	Key  string          `json:"key"` // the message, "chat:msg"
	Data json.RawMessage `json:"data"`
}
