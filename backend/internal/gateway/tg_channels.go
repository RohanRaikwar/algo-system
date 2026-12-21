package gateway

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// tgChannelsView is GET /api/telegram/channels: the followed channels and
// the account's joined channels/groups for the "add" picker.
type tgChannelsView struct {
	Channels []model.TGChannel `json:"channels"`
	Dialogs  []model.TGDialog  `json:"dialogs"`
	// Editable: the gateway has TG_ADMIN_PIN set (saving needs it).
	Editable bool `json:"editable"`
}

// tgChannelStore is the Redis side of the channel list (fake in tests).
type tgChannelStore interface {
	get(ctx context.Context, key string) (string, error) // "" when missing
	save(ctx context.Context, list string) error         // set TGChannelsKey and publish TGChannelsChannel
}

type redisTGChannelStore struct{ rdb *goredis.Client }

func (s redisTGChannelStore) get(ctx context.Context, key string) (string, error) {
	v, err := s.rdb.Get(ctx, key).Result()
	if err == goredis.Nil {
		return "", nil
	}
	return v, err
}

func (s redisTGChannelStore) save(ctx context.Context, list string) error {
	pipe := s.rdb.TxPipeline()
	pipe.Set(ctx, model.TGChannelsKey, list, 0)
	pipe.Publish(ctx, model.TGChannelsChannel, list)
	_, err := pipe.Exec(ctx)
	return err
}

// makeTGChannelsHandler serves GET (list) and POST (replace the list)
// /api/telegram/channels. Edit authorization is the dashboard session:
// AuthGate (TG_ADMIN_PIN) already guards every /api request, so reaching POST
// means the caller is logged in. With no PIN set, auth is off and the whole
// dashboard is open — editing stays off so an open instance is read-only.
func makeTGChannelsHandler(store tgChannelStore, pin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		SetCORS(w, r)
		w.Header().Set("Content-Type", "application/json")
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		switch r.Method {
		case http.MethodOptions:
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			v := tgChannelsView{Channels: []model.TGChannel{}, Dialogs: []model.TGDialog{}, Editable: pin != ""}
			if raw, err := store.get(ctx, model.TGChannelsKey); err == nil && raw != "" {
				_ = json.Unmarshal([]byte(raw), &v.Channels)
			}
			if raw, err := store.get(ctx, model.TGDialogsKey); err == nil && raw != "" {
				_ = json.Unmarshal([]byte(raw), &v.Dialogs)
			}
			_ = json.NewEncoder(w).Encode(v)
		case http.MethodPost:
			if pin == "" {
				http.Error(w, "editing is off: set TG_ADMIN_PIN on the gateway", http.StatusForbidden)
				return
			}
			// Logged in already (AuthGate validated the session token on the
			// Authorization header); no separate PIN check here.
			var list []model.TGChannel
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&list); err != nil {
				http.Error(w, "invalid JSON", http.StatusBadRequest)
				return
			}
			list, err := model.ValidateTGChannels(list)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			b, _ := json.Marshal(list)
			if err := store.save(ctx, string(b)); err != nil {
				http.Error(w, "save failed", http.StatusBadGateway)
				return
			}
			log.Printf("[gateway] Telegram channels saved: %d", len(list))
			_ = json.NewEncoder(w).Encode(map[string]any{"channels": list})
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}
}
