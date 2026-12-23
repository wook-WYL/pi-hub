// Package config persists the PC server's local JSON configuration:
// the last chosen uplink/downlink interfaces, share mode and related
// preferences, so reopening Pi-Hub restores the previous setup.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// Config is the persisted PC-side configuration. It deliberately
// never stores passwords, SSH keys or agent tokens.
type Config struct {
	Uplink        string `json:"uplink,omitempty"`
	Downlink      string `json:"downlink,omitempty"`
	ShareMode     string `json:"share_mode,omitempty"` // netnat | ics (Windows); ignored on Linux
	AutoShare     bool   `json:"auto_share"`           // enable sharing automatically when the cable is plugged in
	Listen        string `json:"listen,omitempty"`
	KnownHosts    string `json:"known_hosts,omitempty"`
	HostKeyPolicy string `json:"host_key_policy,omitempty"` // tofu | strict | insecure
	SSHUser       string `json:"ssh_user,omitempty"`        // last used SSH username (not a secret)
	Theme         string `json:"theme,omitempty"`           // auto | light | dark
}

// DefaultPath returns <user-config-dir>/pi-hub/config.json.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate user config dir: %w", err)
	}
	return filepath.Join(dir, "pi-hub", "config.json"), nil
}

// Store is a concurrency-safe config holder bound to a file path.
type Store struct {
	mu   sync.RWMutex
	path string
	cfg  Config
}

// Load reads the config at path (or the default path when empty).
// A missing file is not an error: defaults are returned.
func Load(path string) (*Store, error) {
	if path == "" {
		p, err := DefaultPath()
		if err != nil {
			return nil, err
		}
		path = p
	}
	s := &Store{path: path, cfg: Config{ShareMode: "netnat", HostKeyPolicy: "tofu", Theme: "auto"}}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	if len(data) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(data, &s.cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	s.cfg = s.cfg.normalized()
	return s, nil
}

func (c Config) normalized() Config {
	if c.ShareMode != "ics" {
		c.ShareMode = "netnat"
	}
	switch c.HostKeyPolicy {
	case "strict", "insecure":
	default:
		c.HostKeyPolicy = "tofu"
	}
	switch c.Theme {
	case "light", "dark":
	default:
		c.Theme = "auto"
	}
	return c
}

// Path returns the backing file path.
func (s *Store) Path() string { return s.path }

// Get returns a copy of the current config.
func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// Update replaces the config and persists it atomically
// (write to a temp file in the same directory, then rename).
func (s *Store) Update(cfg Config) error {
	cfg = cfg.normalized()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveLocked(cfg); err != nil {
		return err
	}
	s.cfg = cfg
	return nil
}

// Patch mutates the config via fn and persists the result.
func (s *Store) Patch(fn func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.cfg
	fn(&cfg)
	cfg = cfg.normalized()
	if err := s.saveLocked(cfg); err != nil {
		return err
	}
	s.cfg = cfg
	return nil
}

func (s *Store) saveLocked(cfg Config) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config dir %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("save config %s: %w", s.path, err)
	}
	return nil
}
