// Package store keeps secrets, options and the server cache of the user.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zalando/go-keyring"

	"airvpn-tui/internal/api"
)

const (
	service   = "airvpn-tui"
	itemKey   = "api-key"
	itemWG    = "wireguard"
	probeItem = "probe"
)

// ErrNotFound means that the store has no such secret.
var ErrNotFound = errors.New("secret not found")

type Store struct {
	configDir, cacheDir string
	keyring             bool
}

// Open selects the Secret Service if it operates, else a private file.
func Open() (*Store, error) {
	cfg, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	s := &Store{configDir: filepath.Join(cfg, service), cacheDir: filepath.Join(cache, service)}
	_, err = keyring.Get(service, probeItem)
	s.keyring = err == nil || errors.Is(err, keyring.ErrNotFound)
	return s, nil
}

// Backend is the name of the secret store in use.
func (s *Store) Backend() string {
	if s.keyring {
		return "system keyring"
	}
	return s.secretFile() + " (mode 0600)"
}

func (s *Store) secretFile() string { return filepath.Join(s.configDir, "secrets.json") }

func (s *Store) get(item string) (string, error) {
	if s.keyring {
		v, err := keyring.Get(service, item)
		if err == nil {
			return v, nil
		}
		if !errors.Is(err, keyring.ErrNotFound) {
			return "", fmt.Errorf("keyring: %w", err)
		}
	}
	m, err := s.readFile()
	if err != nil {
		return "", err
	}
	if v, ok := m[item]; ok {
		return v, nil
	}
	return "", ErrNotFound
}

func (s *Store) set(item, value string) error {
	if s.keyring {
		if keyring.Set(service, item, value) == nil {
			return nil
		}
		s.keyring = false // Use the file, and show that in Backend.
	}
	m, err := s.readFile()
	if err != nil {
		return err
	}
	m[item] = value
	return writeJSON(s.secretFile(), m)
}

func (s *Store) readFile() (map[string]string, error) {
	m := map[string]string{}
	err := readJSON(s.secretFile(), &m)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	return m, err
}

func (s *Store) APIKey() (string, error)  { return s.get(itemKey) }
func (s *Store) SetAPIKey(k string) error { return s.set(itemKey, k) }

// DeviceKeys holds the WireGuard configuration of one AirVPN device.
type DeviceKeys struct {
	Device string       `json:"device"`
	Config api.WGConfig `json:"config"`
}

func (s *Store) DeviceKeys() (DeviceKeys, error) {
	var d DeviceKeys
	v, err := s.get(itemWG)
	if err != nil {
		return d, err
	}
	return d, json.Unmarshal([]byte(v), &d)
}

func (s *Store) SetDeviceKeys(d DeviceKeys) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return s.set(itemWG, string(b))
}

// Options are the settings of the user. They contain no secrets.
type Options struct {
	Device        string   `json:"device"`
	Port          int      `json:"port"`
	Entry         int      `json:"entry"`
	EntryIPv6     bool     `json:"entry_ipv6"`
	ExitIPv4Only  bool     `json:"exit_ipv4_only"`
	MTU           int      `json:"mtu"`
	Keepalive     int      `json:"keepalive"`
	KillSwitch    bool     `json:"kill_switch"`
	ExitDirect    bool     `json:"exit_node_direct"`
	SplitMode     string   `json:"split_mode"`
	SplitServices []string `json:"split_services"`
	Favorites     []string `json:"favorites"`
	Sort          string   `json:"sort"`
	LastServer    string   `json:"last_server"`
	NoOnion       bool     `json:"no_onion"`
}

func defaults() Options {
	host, _ := os.Hostname() // An empty name fails later with a clear message.
	host, _, _ = strings.Cut(host, ".")
	return Options{Device: host, Port: 1637, Entry: 1, MTU: 1320, Keepalive: 15, SplitMode: "off", Sort: "name"}
}

func (s *Store) optionsFile() string { return filepath.Join(s.configDir, "options.json") }

func (s *Store) Options() (Options, error) {
	o := defaults()
	err := readJSON(s.optionsFile(), &o)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if !api.ValidPort(o.Entry, o.Port) {
		o.Entry, o.Port = 1, 1637
	}
	return o, err
}

func (s *Store) SetOptions(o Options) error { return writeJSON(s.optionsFile(), o) }

func (s *Store) CachedServers() []api.Server {
	var v []api.Server
	if readJSON(filepath.Join(s.cacheDir, "servers.json"), &v) != nil {
		return nil // The cache is optional.
	}
	return v
}

func (s *Store) CacheServers(v []api.Server) error {
	return writeJSON(filepath.Join(s.cacheDir, "servers.json"), v)
}

// OldKeyFile is the key file that earlier scripts used.
func OldKeyFile() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".ssh", "airvpn.apikey")
}

// ReadOldKey reads AIRVPN_API_KEY from the shell file, or a bare key.
func ReadOldKey(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
		if v, ok := strings.CutPrefix(line, "AIRVPN_API_KEY="); ok {
			line = v
		} else if strings.ContainsAny(line, "=# ") {
			continue
		}
		if line = strings.Trim(line, `"'`); line != "" {
			return line, nil
		}
	}
	return "", fmt.Errorf("no key in %s", path)
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// writeJSON replaces a file atomically with mode 0600.
func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // Mode 0600.
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
