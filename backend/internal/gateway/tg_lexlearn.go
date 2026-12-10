package gateway

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// tgLexStore is the Redis side of the learnt shapes (fake in tests).
type tgLexStore interface {
	shapesAll(ctx context.Context) (map[string]string, error) // TGLexLearnKey
	command(ctx context.Context, c model.TGLexLearnCmd) error // publish TGLexLearnChannel
}

type redisLexStore struct{ rdb *goredis.Client }

func (s redisLexStore) shapesAll(ctx context.Context) (map[string]string, error) {
	return s.rdb.HGetAll(ctx, model.TGLexLearnKey).Result()
}

func (s redisLexStore) command(ctx context.Context, c model.TGLexLearnCmd) error {
	b, _ := json.Marshal(c)
	return s.rdb.Publish(ctx, model.TGLexLearnChannel, b).Err()
}

// makeTGLexLearnHandler serves GET (the learnt shapes, newest first) and
// POST {shape, action: reject|reset} /api/telegram/lexlearn. POST needs
// "Authorization: Bearer <TG_ADMIN_PIN>"; with no PIN set, it is off.
func makeTGLexLearnHandler(store tgLexStore, pin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		switch r.Method {
		case http.MethodOptions:
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			raw, err := store.shapesAll(ctx)
			if err != nil {
				http.Error(w, "read failed", http.StatusBadGateway)
				return
			}
			shapes := make([]model.TGLexShape, 0, len(raw))
			for _, v := range raw {
				var s model.TGLexShape
				if json.Unmarshal([]byte(v), &s) == nil {
					shapes = append(shapes, s)
				}
			}
			sort.Slice(shapes, func(i, j int) bool { return shapes[i].Updated.After(shapes[j].Updated) })
			_ = json.NewEncoder(w).Encode(map[string]any{"shapes": shapes, "editable": pin != ""})
		case http.MethodPost:
			if pin == "" {
				http.Error(w, "editing is off: set TG_ADMIN_PIN on the gateway", http.StatusForbidden)
				return
			}
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(pin)) != 1 {
				time.Sleep(500 * time.Millisecond) // slow down guessing
				http.Error(w, "wrong PIN", http.StatusUnauthorized)
				return
			}
			var c model.TGLexLearnCmd
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&c); err != nil {
				http.Error(w, "invalid JSON", http.StatusBadRequest)
				return
			}
			if c.Action != "reject" && c.Action != "reset" {
				http.Error(w, "action must be reject or reset", http.StatusBadRequest)
				return
			}
			raw, err := store.shapesAll(ctx)
			if err != nil {
				http.Error(w, "read failed", http.StatusBadGateway)
				return
			}
			if _, ok := raw[c.Shape]; !ok {
				http.Error(w, "no such shape", http.StatusNotFound)
				return
			}
			if err := store.command(ctx, c); err != nil {
				http.Error(w, "send failed", http.StatusBadGateway)
				return
			}
			log.Printf("[gateway] Telegram learnt shape %q: %s", c.Shape, c.Action)
			_ = json.NewEncoder(w).Encode(c)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}
}
