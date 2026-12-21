package tgsignal

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/go-redis/redis/v8"

	"trading-systemv1/internal/model"
)

// memStore is an in-memory channelStore for tests.
type memStore struct {
	mu      sync.Mutex
	raw     []byte
	loadErr error
	saves   int
}

func (m *memStore) loadRaw(context.Context) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadErr != nil {
		return nil, m.loadErr
	}
	return m.raw, nil
}

func (m *memStore) saveRaw(_ context.Context, raw []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.raw = append([]byte(nil), raw...)
	m.saves++
	return nil
}

func listJSON(t *testing.T, names ...string) []byte {
	t.Helper()
	var list []model.TGChannel
	for i, n := range names {
		list = append(list, model.TGChannel{ChatID: int64(1000 + i), Strategy: n})
	}
	b, err := json.Marshal(list)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func TestChannelBackupRoundTrip(t *testing.T) {
	s := &memStore{}
	want := listJSON(t, "TG_A", "TG_B")
	if err := s.saveRaw(context.Background(), want); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := s.loadRaw(context.Background())
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("round trip: got %s want %s", got, want)
	}
}

func TestChooseChannelSource(t *testing.T) {
	megaList := listJSON(t, "TG_X", "TG_Y", "TG_Z")
	redisList := listJSON(t, "TG_R")

	cases := []struct {
		name       string
		redisRaw   string
		redisErr   error
		restore    func() ([]byte, error)
		wantSource string
		wantRaw    []byte
	}{
		{
			name:       "redis wins when present",
			redisRaw:   string(redisList),
			redisErr:   nil,
			restore:    func() ([]byte, error) { return megaList, nil },
			wantSource: "redis",
			wantRaw:    redisList,
		},
		{
			name:       "mega restores on empty redis",
			redisErr:   redis.Nil,
			restore:    func() ([]byte, error) { return megaList, nil },
			wantSource: "mega",
			wantRaw:    megaList,
		},
		{
			name:       "nothing when redis and mega empty (no env seed)",
			redisErr:   redis.Nil,
			restore:    func() ([]byte, error) { return nil, nil },
			wantSource: "",
			wantRaw:    nil,
		},
		{
			name:       "invalid mega json yields nothing",
			redisErr:   redis.Nil,
			restore:    func() ([]byte, error) { return []byte("{not json"), nil },
			wantSource: "",
			wantRaw:    nil,
		},
		{
			name:       "mega error yields nothing",
			redisErr:   redis.Nil,
			restore:    func() ([]byte, error) { return nil, errors.New("mega down") },
			wantSource: "",
			wantRaw:    nil,
		},
		{
			name:       "no backup configured, empty redis, nothing",
			redisErr:   redis.Nil,
			restore:    nil,
			wantSource: "",
			wantRaw:    nil,
		},
		{
			name:       "empty redis string treated as absent",
			redisRaw:   "   ",
			redisErr:   nil,
			restore:    func() ([]byte, error) { return megaList, nil },
			wantSource: "mega",
			wantRaw:    megaList,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, source := chooseChannelSource(tc.redisRaw, tc.redisErr, tc.restore)
			if source != tc.wantSource {
				t.Fatalf("source = %q, want %q", source, tc.wantSource)
			}
			if string(raw) != string(tc.wantRaw) {
				t.Fatalf("raw = %s, want %s", raw, tc.wantRaw)
			}
		})
	}
}

func TestValidChannelList(t *testing.T) {
	if !validChannelList(listJSON(t, "TG_A")) {
		t.Fatal("a one-channel list should be valid")
	}
	if validChannelList([]byte("[]")) {
		t.Fatal("empty list should be invalid")
	}
	if validChannelList(nil) {
		t.Fatal("nil should be invalid")
	}
	if validChannelList([]byte("{bad")) {
		t.Fatal("bad JSON should be invalid")
	}
}
