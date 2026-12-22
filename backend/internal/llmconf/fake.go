//go:build llmfake

package llmconf

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// End-to-end runs against local fakes: go build -tags llmfake. The settings
// file is $LLMFAKE_DIR/tgsignal-llm.json and local addresses are allowed.
// Never used in a normal build.
func init() {
	allowLocal = true
	fakeStore = func() Store { return fileStore(filepath.Join(os.Getenv("LLMFAKE_DIR"), FileName)) }
}

type fileStore string

func (f fileStore) Load(context.Context) ([]byte, error) {
	b, err := os.ReadFile(string(f))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}
func (f fileStore) Save(_ context.Context, raw []byte) error {
	return os.WriteFile(string(f), raw, 0o600)
}
func (f fileStore) Reset() {}
