package exitwatch

import (
	"encoding/json"
	"fmt"
	"time"
)

// Wire shape of the analyst level feed, decoded locally so exitwatch does
// not import the analyst package for it.

// analyst LevelUpdateEvent (internal/analyst/model.go).
type analystLevelsMsg struct {
	Token  string `json:"token"`
	Levels []struct {
		Price     int64     `json:"price"`
		Type      string    `json:"type"`
		CreatedAt time.Time `json:"created_at"`
	} `json:"levels"`
}

// parseAnalystLevels returns the index token and its levels.
func parseAnalystLevels(b []byte) (string, []Level, error) {
	var m analystLevelsMsg
	if err := json.Unmarshal(b, &m); err != nil {
		return "", nil, fmt.Errorf("analyst levels: %w", err)
	}
	if m.Token == "" {
		return "", nil, fmt.Errorf("analyst levels: no token")
	}
	ls := make([]Level, 0, len(m.Levels))
	for _, l := range m.Levels {
		if l.Price > 0 {
			ls = append(ls, Level{Price: l.Price, Type: analystPrefix + l.Type, Since: l.CreatedAt})
		}
	}
	return m.Token, ls, nil
}
