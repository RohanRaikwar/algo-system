package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	goredis "github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// A page from before the lots setting saves without them: the stored ones stay.
func TestKeepStoredLots(t *testing.T) {
	c := TradingConfig{}
	c.keepStoredLots([]byte(`{"lots":{"SENSEX":2}}`))
	if c.Lots["SENSEX"] != 2 {
		t.Fatalf("lots lost: %v", c.Lots)
	}
	c = TradingConfig{Lots: map[string]int64{"SENSEX": 3}}
	c.keepStoredLots([]byte(`{"lots":{"SENSEX":2}}`))
	if c.Lots["SENSEX"] != 3 {
		t.Fatalf("new lots not kept: %v", c.Lots)
	}
	c = TradingConfig{}
	c.keepStoredLots(nil)
	if c.Lots != nil {
		t.Fatalf("lots from nothing: %v", c.Lots)
	}
}

func TestCheckLotsUsesTheEngineLimits(t *testing.T) {
	snap := []byte(`{"lots":[{"index":"BANKNIFTY","lots":1,"lot_size":30,"max_lots":20}]}`)
	if err := checkTradingLots(map[string]int64{"BANKNIFTY": 21}, snap); err == nil {
		t.Fatal("above the exchange limit accepted")
	}
	if err := checkTradingLots(map[string]int64{"BANKNIFTY": 20, "NIFTY": 1}, snap); err != nil {
		t.Fatal(err)
	}
	if err := checkTradingLots(map[string]int64{"NIFTY": model.MaxLotsPerTrade + 1}, nil); err == nil {
		t.Fatal("no bound without the engine")
	}
	if err := checkTradingLots(map[string]int64{"GOLD": 1}, nil); err == nil {
		t.Fatal("unknown index accepted")
	}
}

// Settings that cannot be read are an error, never the defaults: a page
// saving over those would switch the kill switch off.
func TestTradingConfigGetFailsWhenRedisIsDown(t *testing.T) {
	rdb := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	defer rdb.Close()
	w := httptest.NewRecorder()
	makeTradingConfigHandler(rdb, context.Background(), nil)(w, httptest.NewRequest("GET", "/api/trading/config", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, body %s", w.Code, w.Body)
	}
}
