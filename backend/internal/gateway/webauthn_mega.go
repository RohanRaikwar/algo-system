package gateway

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	mega "github.com/t3rm1n4l/go-mega"
)

// MEGA mirror for WebAuthn credentials: one JSON file at
// <root>/state/webauthn-creds.json, beside the Telegram channel backup. Mirrors
// internal/tgsignal's channelbackup without importing it (go-mega has no context
// support, so ctx is only checked before a blocking call). nil when MEGA is not
// configured, which makes the mirror a no-op (Redis stays the source of truth).

const webauthnBackupName = "webauthn-creds.json"

type megaCredStore struct {
	email, password string
	dir             []string

	mu sync.Mutex
	m  *mega.Mega
}

// newMegaCredStore returns a MEGA-backed mirror, or nil when no credentials set.
func newMegaCredStore() credDurable {
	email := strings.TrimSpace(os.Getenv("MEGA_EMAIL"))
	password := strings.TrimSpace(os.Getenv("MEGA_PASSWORD"))
	if email == "" || password == "" {
		return nil
	}
	root := strings.TrimSpace(os.Getenv("MEGA_ROOT_DIR"))
	if root == "" {
		root = "algo-archive"
	}
	return &megaCredStore{email: email, password: password, dir: []string{root, "state"}}
}

func (s *megaCredStore) client() (*mega.Mega, error) {
	if s.m != nil {
		return s.m, nil
	}
	m := mega.New()
	m.SetRetries(5)
	m.SetTimeOut(2 * time.Minute)
	if err := m.Login(s.email, s.password); err != nil {
		return nil, fmt.Errorf("mega login: %w", err)
	}
	s.m = m
	return m, nil
}

func (s *megaCredStore) load(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.client()
	if err != nil {
		return nil, err
	}
	parent, err := gwMegaFindDir(m, s.dir)
	if err != nil {
		s.m = nil
		return nil, err
	}
	if parent == nil {
		return nil, nil
	}
	node, err := gwMegaChildFile(m, parent, webauthnBackupName)
	if err != nil {
		s.m = nil
		return nil, err
	}
	if node == nil {
		return nil, nil
	}
	tmp, err := os.CreateTemp("", "webauthn-*.json")
	if err != nil {
		return nil, err
	}
	path := tmp.Name()
	tmp.Close()
	defer os.Remove(path)
	if err := m.DownloadFile(node, path, nil); err != nil {
		s.m = nil
		return nil, fmt.Errorf("mega download %s: %w", webauthnBackupName, err)
	}
	return os.ReadFile(path)
}

func (s *megaCredStore) save(ctx context.Context, raw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.client()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "webauthn-*.json")
	if err != nil {
		return err
	}
	path := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(path)
		return err
	}
	tmp.Close()
	defer os.Remove(path)

	parent, err := gwMegaEnsureDir(m, s.dir)
	if err != nil {
		s.m = nil
		return err
	}
	old, err := gwMegaChildFile(m, parent, webauthnBackupName)
	if err != nil {
		s.m = nil
		return err
	}
	if _, err := m.UploadFile(path, parent, webauthnBackupName, nil); err != nil {
		s.m = nil
		return fmt.Errorf("mega upload %s: %w", webauthnBackupName, err)
	}
	if old != nil {
		if err := m.Delete(old, false); err != nil {
			log.Printf("[api_gateway] webauthn backup: could not remove old copy: %v", err)
		}
	}
	return nil
}

func gwMegaChildFile(m *mega.Mega, parent *mega.Node, name string) (*mega.Node, error) {
	children, err := m.FS.GetChildren(parent)
	if err != nil {
		return nil, fmt.Errorf("mega list: %w", err)
	}
	for _, c := range children {
		if c.GetType() == mega.FILE && c.GetName() == name {
			return c, nil
		}
	}
	return nil, nil
}

func gwMegaFindDir(m *mega.Mega, dir []string) (*mega.Node, error) {
	node := m.FS.GetRoot()
	for _, name := range dir {
		next, err := gwMegaFolderChild(m, node, name)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, nil
		}
		node = next
	}
	return node, nil
}

func gwMegaEnsureDir(m *mega.Mega, dir []string) (*mega.Node, error) {
	node := m.FS.GetRoot()
	for _, name := range dir {
		next, err := gwMegaFolderChild(m, node, name)
		if err != nil {
			return nil, err
		}
		if next == nil {
			if next, err = m.CreateDir(name, node); err != nil {
				return nil, fmt.Errorf("mega mkdir %s: %w", name, err)
			}
		}
		node = next
	}
	return node, nil
}

func gwMegaFolderChild(m *mega.Mega, parent *mega.Node, name string) (*mega.Node, error) {
	children, err := m.FS.GetChildren(parent)
	if err != nil {
		return nil, fmt.Errorf("mega list: %w", err)
	}
	for _, c := range children {
		if c.GetType() == mega.FOLDER && c.GetName() == name {
			return c, nil
		}
	}
	return nil, nil
}
