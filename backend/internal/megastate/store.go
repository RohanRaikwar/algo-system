// Package megastate keeps small JSON state files in MEGA, under
// <root>/state/, so they survive a move to another server.
package megastate

import (
	"context"
	"fmt"
	"log"
	"os"
	"sort"
	"sync"
	"time"

	mega "github.com/t3rm1n4l/go-mega"
)

// Store reads and replaces one state file. go-mega holds its session and
// filesystem tree in memory; the login is lazy and reused. go-mega has no
// context support, so ctx is only checked before a blocking call.
type Store struct {
	email, password string
	dir             []string
	name            string
	// Destroy deletes a replaced file for good instead of moving it to
	// MEGA's rubbish bin (files that hold secrets).
	Destroy bool

	mu sync.Mutex
	m  *mega.Mega
}

// New returns the store of the file name, nil without MEGA credentials.
func New(email, password, rootDir, name string) *Store {
	if email == "" || password == "" {
		return nil
	}
	if rootDir == "" {
		rootDir = "algo-archive"
	}
	return &Store{email: email, password: password, dir: []string{rootDir, "state"}, name: name}
}

func (s *Store) client() (*mega.Mega, error) {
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

// Reset drops the session, so the next call logs in and lists the files
// anew (the listing of a long session can lag behind another process).
func (s *Store) Reset() {
	s.mu.Lock()
	s.m = nil
	s.mu.Unlock()
}

// Load returns the file's content, nil without an error when there is none.
func (s *Store) Load(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.client()
	if err != nil {
		return nil, err
	}
	parent, err := s.folder(m, false)
	if err != nil {
		s.m = nil
		return nil, err
	}
	if parent == nil {
		return nil, nil // state folder not created yet
	}
	files, err := s.files(m, parent)
	if err != nil {
		s.m = nil
		return nil, err
	}
	if len(files) == 0 {
		return nil, nil
	}
	path, err := tempFile(nil)
	if err != nil {
		return nil, err
	}
	defer os.Remove(path)
	if err := m.DownloadFile(files[0], path, nil); err != nil {
		s.m = nil
		return nil, fmt.Errorf("mega download %s: %w", s.name, err)
	}
	return os.ReadFile(path)
}

// Save replaces the file. The new one is uploaded before the old one is
// removed, so a failed upload never leaves the folder empty.
func (s *Store) Save(ctx context.Context, raw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.client()
	if err != nil {
		return err
	}
	path, err := tempFile(raw)
	if err != nil {
		return err
	}
	defer os.Remove(path)
	parent, err := s.folder(m, true)
	if err != nil {
		s.m = nil
		return err
	}
	old, err := s.files(m, parent)
	if err != nil {
		s.m = nil
		return err
	}
	if _, err := m.UploadFile(path, parent, s.name, nil); err != nil {
		s.m = nil
		return fmt.Errorf("mega upload %s: %w", s.name, err)
	}
	// MEGA allows duplicate names; drop the previous copies.
	for _, f := range old {
		if err := m.Delete(f, s.Destroy); err != nil {
			log.Printf("[megastate] %s: could not remove an old copy: %v", s.name, err)
		}
	}
	return nil
}

// tempFile writes raw to a new file only this user can read.
func tempFile(raw []byte) (string, error) {
	f, err := os.CreateTemp("", "megastate-*") // mode 0600
	if err != nil {
		return "", err
	}
	_, err = f.Write(raw)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// files are the copies of the file in parent, newest first.
func (s *Store) files(m *mega.Mega, parent *mega.Node) ([]*mega.Node, error) {
	children, err := m.FS.GetChildren(parent)
	if err != nil {
		return nil, fmt.Errorf("mega list: %w", err)
	}
	var out []*mega.Node
	for _, c := range children {
		if c.GetType() == mega.FILE && c.GetName() == s.name {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].GetTimeStamp().After(out[j].GetTimeStamp()) })
	return out, nil
}

// folder walks to the state folder; a missing one is created, or nil.
func (s *Store) folder(m *mega.Mega, create bool) (*mega.Node, error) {
	node := m.FS.GetRoot()
	for _, name := range s.dir {
		children, err := m.FS.GetChildren(node)
		if err != nil {
			return nil, fmt.Errorf("mega list: %w", err)
		}
		var next *mega.Node
		for _, c := range children {
			if c.GetType() == mega.FOLDER && c.GetName() == name {
				next = c
				break
			}
		}
		if next == nil {
			if !create {
				return nil, nil
			}
			if next, err = m.CreateDir(name, node); err != nil {
				return nil, fmt.Errorf("mega mkdir %s: %w", name, err)
			}
		}
		node = next
	}
	return node, nil
}
