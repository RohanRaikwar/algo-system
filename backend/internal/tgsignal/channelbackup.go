package tgsignal

import (
	"context"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	mega "github.com/t3rm1n4l/go-mega"
)

// channelStore persists the followed-channel list (model.TGChannel JSON) in
// durable, cross-VM storage. A fresh Redis on a new machine is refilled from
// it (loadRaw) instead of falling back to the thinner env seed, and every
// dashboard edit is mirrored into it (saveRaw). The implementation is MEGA,
// but the interface keeps the restore/backup logic testable without MEGA.
type channelStore interface {
	// loadRaw returns the stored JSON, or (nil, nil) when none is stored.
	loadRaw(ctx context.Context) ([]byte, error)
	// saveRaw overwrites the stored JSON.
	saveRaw(ctx context.Context, raw []byte) error
}

// MEGA state files under <rootDir>/state/. Each is one JSON blob mirrored on
// every dashboard edit and restored into a fresh Redis.
const (
	channelBackupName = "tgsignal-channels.json" // followed-channel list
	lexBackupName     = "tgsignal-lexlearn.json" // learnt lexicon shapes
)

// megaChannelStore keeps the channel list as one JSON file at
// <rootDir>/state/tgsignal-channels.json in MEGA. go-mega holds its session
// and filesystem tree in memory; the login is lazy and reused. It mirrors
// internal/archiver's MEGA client (go-mega has no context support, so ctx is
// only checked before a blocking call), without importing it.
type megaChannelStore struct {
	email, password string
	dir             []string // folder path under the MEGA root
	name            string   // the state file this store reads/writes

	mu sync.Mutex
	m  *mega.Mega
}

// newMegaChannelStore returns a MEGA-backed store for one state file (name),
// or nil when no MEGA credentials are set (the backup/restore feature is then
// a no-op and behaviour is unchanged).
func newMegaChannelStore(email, password, rootDir, name string) channelStore {
	if email == "" || password == "" {
		return nil
	}
	if rootDir == "" {
		rootDir = "algo-archive"
	}
	return &megaChannelStore{email: email, password: password, dir: []string{rootDir, "state"}, name: name}
}

func (s *megaChannelStore) client() (*mega.Mega, error) {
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

// loadRaw downloads the channel-list file. A missing file or folder returns
// (nil, nil); the caller then falls back to the env seed.
func (s *megaChannelStore) loadRaw(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.client()
	if err != nil {
		return nil, err
	}
	parent, err := megaFindDir(m, s.dir)
	if err != nil {
		s.m = nil
		return nil, err
	}
	if parent == nil {
		return nil, nil // state folder not created yet
	}
	node, err := megaChildFile(m, parent, s.name)
	if err != nil {
		s.m = nil
		return nil, err
	}
	if node == nil {
		return nil, nil
	}
	tmp, err := os.CreateTemp("", "tgchannels-*.json")
	if err != nil {
		return nil, err
	}
	path := tmp.Name()
	tmp.Close()
	defer os.Remove(path)
	if err := m.DownloadFile(node, path, nil); err != nil {
		s.m = nil
		return nil, fmt.Errorf("mega download %s: %w", s.name, err)
	}
	return os.ReadFile(path)
}

// saveRaw writes raw as the channel-list file, replacing any existing one.
// The new file is uploaded before the old one is removed, so a failed upload
// never leaves the folder empty.
func (s *megaChannelStore) saveRaw(ctx context.Context, raw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.client()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "tgchannels-*.json")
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

	parent, err := megaEnsureDir(m, s.dir)
	if err != nil {
		s.m = nil
		return err
	}
	old, err := megaChildFile(m, parent, s.name)
	if err != nil {
		s.m = nil
		return err
	}
	if _, err := m.UploadFile(path, parent, s.name, nil); err != nil {
		s.m = nil
		return fmt.Errorf("mega upload %s: %w", s.name, err)
	}
	// MEGA allows duplicate names; drop the previous copy so one file remains.
	if old != nil {
		if err := m.Delete(old, false); err != nil {
			log.Printf("[tgsignal] channel backup: could not remove old copy: %v", err)
		}
	}
	return nil
}

// megaChildFile returns the FILE child of parent named name, or nil.
func megaChildFile(m *mega.Mega, parent *mega.Node, name string) (*mega.Node, error) {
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

// megaFindDir walks dir from the MEGA root without creating anything; it
// returns nil when a folder on the path is missing.
func megaFindDir(m *mega.Mega, dir []string) (*mega.Node, error) {
	node := m.FS.GetRoot()
	for _, name := range dir {
		next, err := megaFolderChild(m, node, name)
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

// megaEnsureDir walks dir from the MEGA root, creating missing folders.
func megaEnsureDir(m *mega.Mega, dir []string) (*mega.Node, error) {
	node := m.FS.GetRoot()
	for _, name := range dir {
		next, err := megaFolderChild(m, node, name)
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

// megaFolderChild returns the FOLDER child of parent named name, or nil.
func megaFolderChild(m *mega.Mega, parent *mega.Node, name string) (*mega.Node, error) {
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
