// Package config loads, validates, saves and watches config.json.
package config

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/slznw/homelab-monitor/pkg/api"
)

// Module is per-module configuration. Settings is a flat string map so any
// module can define its own keys without touching the core schema. Rules is
// the typed alert-rule list (only the alerts module consumes it today).
type Module struct {
	Enabled  bool              `json:"enabled"`
	Settings map[string]string `json:"settings,omitempty"`
	Rules    []api.Rule        `json:"rules,omitempty"`
}

// Config is the on-disk schema.
type Config struct {
	Listen     string            `json:"listen"`
	PluginsDir string            `json:"plugins_dir"`
	LogBuffer  int               `json:"log_buffer"`
	Modules    map[string]Module `json:"modules"`
}

// Default is what gets written when config.json does not exist yet.
// The two read-only modules are enabled explicitly: nothing else starts.
func Default() Config {
	return Config{
		Listen:     "0.0.0.0:7777",
		PluginsDir: "plugins",
		LogBuffer:  500,
		Modules: map[string]Module{
			"system":  {Enabled: true},
			"storage": {Enabled: true},
			"systemd": {
				Enabled: true,
				Settings: map[string]string{
					"allow_control": "false",
					"units":         "",
				},
			},
		},
	}
}

// Normalize fills defaults and clamps ranges.
func (c *Config) Normalize() {
	if c.Listen == "" {
		c.Listen = "0.0.0.0:7777"
	}
	if c.PluginsDir == "" {
		c.PluginsDir = "plugins"
	}
	if c.LogBuffer <= 0 {
		c.LogBuffer = 500
	}
	if c.LogBuffer < 50 {
		c.LogBuffer = 50
	}
	if c.LogBuffer > 10000 {
		c.LogBuffer = 10000
	}
	if c.Modules == nil {
		c.Modules = map[string]Module{}
	}
	for name, m := range c.Modules {
		if m.Settings == nil {
			m.Settings = map[string]string{}
		}
		c.Modules[name] = m
	}
}

func (c Config) clone() Config {
	out := c
	out.Modules = make(map[string]Module, len(c.Modules))
	for k, v := range c.Modules {
		s := make(map[string]string, len(v.Settings))
		for sk, sv := range v.Settings {
			s[sk] = sv
		}
		var rules []api.Rule
		if len(v.Rules) > 0 {
			rules = make([]api.Rule, len(v.Rules))
			copy(rules, v.Rules)
		}
		out.Modules[k] = Module{Enabled: v.Enabled, Settings: s, Rules: rules}
	}
	return out
}

// Store owns the config file and its in-memory copy.
type Store struct {
	path string

	mu      sync.RWMutex
	cfg     Config
	mod     time.Time
	size    int64
	badMod  time.Time
	badSize int64
}

// Open reads path or creates it with defaults.
func Open(path string) (*Store, error) {
	s := &Store{path: path}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		cfg := Default()
		if err := writeAtomic(path, cfg); err != nil {
			return nil, err
		}
		s.cfg = cfg
		s.stamp()
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.Normalize()
	s.cfg = cfg
	s.stamp()
	return s, nil
}

// Path returns the config file location.
func (s *Store) Path() string { return s.path }

// Get returns a deep copy of the current config.
func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.clone()
}

// Save validates, persists and installs cfg.
func (s *Store) Save(cfg Config) (Config, error) {
	cfg.Normalize()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := writeAtomic(s.path, cfg); err != nil {
		return Config{}, err
	}
	s.cfg = cfg
	s.stampLocked()
	return cfg.clone(), nil
}

// Update mutates a copy, persists it and returns the new config.
func (s *Store) Update(fn func(*Config) error) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg.clone()
	if err := fn(&next); err != nil {
		return Config{}, err
	}
	next.Normalize()
	if err := writeAtomic(s.path, next); err != nil {
		return Config{}, err
	}
	s.cfg = next
	s.stampLocked()
	return next.clone(), nil
}

// Override mutates the in-memory config without touching the disk. Used for
// -listen / -plugins flags.
func (s *Store) Override(fn func(*Config)) Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.cfg.clone()
	fn(&next)
	next.Normalize()
	s.cfg = next
	return next.clone()
}

// Watch polls the file and calls onChange after a successful external edit.
// A broken edit is reported through onErr and the last good config is kept.
func (s *Store) Watch(ctx context.Context, every time.Duration, onChange func(Config), onErr func(error)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if !s.changed() {
				continue
			}
			cfg, err := s.reload()
			if err != nil {
				s.markBad()
				if onErr != nil {
					onErr(err)
				}
				continue
			}
			if onChange != nil {
				onChange(cfg)
			}
		}
	}
}

func (s *Store) changed() bool {
	fi, err := os.Stat(s.path)
	if err != nil {
		return false
	}
	s.mu.RLock()
	mod, size, badMod, badSize := s.mod, s.size, s.badMod, s.badSize
	s.mu.RUnlock()
	// A file we already rejected is not news: do not re-report it every tick.
	if fi.ModTime().Equal(badMod) && fi.Size() == badSize {
		return false
	}
	return !fi.ModTime().Equal(mod) || fi.Size() != size
}

// markBad remembers a fingerprint we failed to parse.
func (s *Store) markBad() {
	fi, err := os.Stat(s.path)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.badMod = fi.ModTime()
	s.badSize = fi.Size()
	s.mu.Unlock()
}

func (s *Store) reload() (Config, error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", s.path, err)
	}
	cfg.Normalize()
	s.mu.Lock()
	s.cfg = cfg
	s.stampLocked()
	out := cfg.clone()
	s.mu.Unlock()
	return out, nil
}

// stamp records the file fingerprint without holding the lock.
func (s *Store) stamp() {
	fi, err := os.Stat(s.path)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.mod = fi.ModTime()
	s.size = fi.Size()
	s.mu.Unlock()
}

// stampLocked records the file fingerprint. Caller must hold s.mu.
func (s *Store) stampLocked() {
	fi, err := os.Stat(s.path)
	if err != nil {
		return
	}
	s.mod = fi.ModTime()
	s.size = fi.Size()
}

func writeAtomic(path string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil {
		os.Remove(name)
		return werr
	}
	if cerr != nil {
		os.Remove(name)
		return cerr
	}
	if err := os.Chmod(name, 0o644); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		// Windows refuses to rename over an existing file.
		os.Remove(path)
		if err := os.Rename(name, path); err != nil {
			os.Remove(name)
			return err
		}
	}
	return nil
}
