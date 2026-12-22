package redis

import (
	"context"
	"log"
	"time"

	goredis "github.com/go-redis/redis/v8"
)

// followBlock is how long one XREAD waits for a new entry; a new entry
// returns it at once.
const followBlock = 5 * time.Second

// FollowStream runs handle for the payload (field "p") of each entry of
// stream, in order, from the last id applied (saved in lastKey after each
// one), so entries written while the reader was away are read when it is
// back. An entry handled but not yet saved when the process stopped is read
// again: handle must be safe to run twice. The first run, with no saved id,
// starts after the stream's newest entry. who prefixes the log lines.
func FollowStream(ctx context.Context, client *goredis.Client, who, stream, lastKey string, handle func(string)) {
	// A concrete start id, never "$": "$" means "after the newest entry
	// at this call", so an entry written between two reads would be
	// skipped. Without a saved id, start after the newest entry now.
	last := ""
	backoff := time.Second
	for ctx.Err() == nil && last == "" {
		id, err := client.Get(ctx, lastKey).Result()
		if err == nil && id != "" {
			last = id
			log.Printf("[%s] %s: reading from %s", who, stream, last)
			break
		}
		if err == nil || err == goredis.Nil {
			var newest []goredis.XMessage
			if newest, err = client.XRevRangeN(ctx, stream, "+", "-", 1).Result(); err == nil {
				start := "0-0"
				if len(newest) == 1 {
					start = newest[0].ID
				}
				// Saved now: a restart before the first entry must not
				// start later than this.
				if err = client.Set(ctx, lastKey, start, 0).Err(); err == nil {
					last = start
					log.Printf("[%s] %s: no saved position, reading entries after %s", who, stream, last)
					break
				}
			}
		}
		log.Printf("[%s] ⚠️  %s: last id: %v — retry in %s", who, stream, err, backoff)
		if !sleep(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 30*time.Second)
	}
	backoff = time.Second
	for ctx.Err() == nil {
		next, _, err := readAfter(ctx, client, who, stream, lastKey, last, followBlock, handle)
		last = next
		if err == nil {
			backoff = time.Second
			continue
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("[%s] ⚠️  %s read: %v — retry in %s", who, stream, err, backoff)
		if !sleep(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// CatchUpStream handles the entries of stream after the saved id and
// returns how many, without waiting for new ones. Without a saved id there
// is nothing to catch up. FollowStream goes on from there.
func CatchUpStream(ctx context.Context, client *goredis.Client, who, stream, lastKey string, handle func(string)) (int, error) {
	last, err := client.Get(ctx, lastKey).Result()
	if err == goredis.Nil {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	total := 0
	for {
		next, n, err := readAfter(ctx, client, who, stream, lastKey, last, -1, handle)
		total += n
		if err != nil || n == 0 {
			return total, err
		}
		last = next
	}
}

// readAfter handles one batch of entries after last, waiting up to block
// for the first (< 0: not at all), and returns the new last id.
func readAfter(ctx context.Context, client *goredis.Client, who, stream, lastKey, last string, block time.Duration, handle func(string)) (string, int, error) {
	res, err := client.XRead(ctx, &goredis.XReadArgs{Streams: []string{stream, last}, Count: 100, Block: block}).Result()
	if err == goredis.Nil {
		return last, 0, nil // nothing new
	}
	if err != nil {
		return last, 0, err
	}
	n := 0
	for _, st := range res {
		for _, m := range st.Messages {
			if p, ok := m.Values["p"].(string); ok {
				handle(p)
			}
			last = m.ID
			n++
			// Not on ctx: a shutdown right after handle must still save,
			// or the restart would run it again.
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if err := client.Set(sctx, lastKey, last, 0).Err(); err != nil {
				log.Printf("[%s] ⚠️  %s: save last id %s: %v", who, stream, last, err)
			}
			cancel()
		}
	}
	return last, n, nil
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
