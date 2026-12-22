package redis

import (
	"context"
	"encoding/json"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// PushTGStateDiff keeps d in model.TGStateDiffsKey. Best effort: the
// caller has logged it.
func PushTGStateDiff(c *goredis.Client, d model.TGStateDiff) {
	b, err := json.Marshal(d)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pipe := c.Pipeline()
	pipe.RPush(ctx, model.TGStateDiffsKey, b)
	pipe.LTrim(ctx, model.TGStateDiffsKey, -model.TGStateDiffsMax, -1)
	_, _ = pipe.Exec(ctx)
}
