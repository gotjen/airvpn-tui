// Package tunnel controls the WireGuard interface, routes, DNS and nftables
// rules. Its write functions need root.
package tunnel

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"airvpn-tui/internal/split"
)

// StateFile records the active connection, without secrets.
const StateFile = "/var/lib/airvpn-tui/state.json"

const (
	Interface = "airvpn0"
	stateFile = StateFile
	lockFile  = "/run/airvpn-tui.lock"
	bootID    = "/proc/sys/kernel/random/boot_id"

	minMTU, maxMTU = 1280, 1500
	maxKeepalive   = 3600
	maxNameLen     = 64
)

// Keys are the secrets of the device. They never go to the state file.
type Keys struct {
	Private   string `json:"private"`
	Preshared string `json:"preshared"`
	Public    string `json:"public"`
}

// Config is everything about a connection that is not secret.
type Config struct {
	Server     string      `json:"server"`
	Country    string      `json:"country"`
	Device     string      `json:"device"`
	Endpoint   string      `json:"endpoint"`
	Addresses  []string    `json:"addresses"`
	DNS        []string    `json:"dns"`
	MTU        int         `json:"mtu"`
	Keepalive  int         `json:"keepalive"`
	KillSwitch bool        `json:"kill_switch"`
	ExitDirect bool        `json:"exit_direct"`
	SplitMode  string      `json:"split_mode"`
	Services   []string    `json:"services"`
	Apps       []split.App `json:"apps"`
}

// Spec is one request for a connection.
type Spec struct {
	Keys   Keys   `json:"keys"`
	Config Config `json:"config"`
}

// State records what the tool changed, so that Down can restore it.
type State struct {
	Config      Config    `json:"config"`
	Since       time.Time `json:"since"`
	Boot        string    `json:"boot"`
	DNSMethod   string    `json:"dns_method"`
	AcceptDNS   bool      `json:"restore_accept_dns"`
	ValidMark   bool      `json:"restore_src_valid_mark"`
	RunScopes   []string  `json:"run_scopes"`
	TailscaleIF bool      `json:"tailscale_dns_link"`
	Warnings    []string  `json:"warnings"`
}

// parsed is a Spec after validation.
type parsed struct {
	private, public wgtypes.Key
	preshared       *wgtypes.Key
	endpoint        *net.UDPAddr
	v4, v6          netip.Prefix // v6 can be invalid (not in use).
	dns             []netip.Addr
}

// parse checks a Spec. The helper runs as root, so it trusts no field.
func (s Spec) parse() (p parsed, err error) {
	c := s.Config
	if p.private, err = wgtypes.ParseKey(s.Keys.Private); err != nil {
		return p, errors.New("invalid private key")
	}
	if p.public, err = wgtypes.ParseKey(s.Keys.Public); err != nil {
		return p, errors.New("invalid public key")
	}
	if s.Keys.Preshared != "" {
		k, err := wgtypes.ParseKey(s.Keys.Preshared)
		if err != nil {
			return p, errors.New("invalid preshared key")
		}
		p.preshared = &k
	}
	ep, err := netip.ParseAddrPort(c.Endpoint)
	if err != nil || ep.Port() == 0 {
		return p, fmt.Errorf("invalid endpoint %q", c.Endpoint)
	}
	p.endpoint = net.UDPAddrFromAddrPort(ep)
	for _, a := range c.Addresses {
		pre, err := netip.ParsePrefix(a)
		if err != nil {
			return p, fmt.Errorf("invalid address %q", a)
		}
		if pre.Addr().Is4() {
			p.v4 = pre
		} else {
			p.v6 = pre
		}
	}
	if !p.v4.IsValid() {
		return p, errors.New("the config has no IPv4 address")
	}
	for _, d := range c.DNS {
		a, err := netip.ParseAddr(d)
		if err != nil {
			return p, fmt.Errorf("invalid DNS server %q", d)
		}
		if a.Is4() || p.v6.IsValid() {
			p.dns = append(p.dns, a)
		}
	}
	if len(p.dns) == 0 {
		return p, errors.New("the config has no DNS server")
	}
	if c.MTU < minMTU || c.MTU > maxMTU {
		return p, fmt.Errorf("the MTU must be %d to %d", minMTU, maxMTU)
	}
	if c.Keepalive < 0 || c.Keepalive > maxKeepalive {
		return p, errors.New("invalid keepalive")
	}
	if !split.ValidMode(c.SplitMode) {
		return p, fmt.Errorf("invalid split tunnel mode %q", c.SplitMode)
	}
	for _, n := range []string{c.Server, c.Country, c.Device} {
		if len(n) > maxNameLen || strings.ContainsFunc(n, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return p, errors.New("invalid name")
		}
	}
	return p, nil
}

func (p parsed) prefixes() []netip.Prefix {
	if p.v6.IsValid() {
		return []netip.Prefix{p.v4, p.v6}
	}
	return []netip.Prefix{p.v4}
}

// ReadState returns nil if the tool changed nothing on this PC.
func ReadState() (*State, error) {
	b, err := os.ReadFile(stateFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("%s: %w", stateFile, err)
	}
	return &s, nil
}

func (s *State) write() error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o755); err != nil {
		return err
	}
	tmp := stateFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, stateFile)
}

// FromEarlierBoot is true if the PC restarted while the VPN was on.
func (s *State) FromEarlierBoot() bool { return s.Boot != currentBoot() }

func currentBoot() string {
	b, err := os.ReadFile(bootID)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// lock stops two copies of the tool from changing the network together.
func lock() (unlock func(), err error) {
	f, err := os.OpenFile(lockFile, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("a different airvpn-tui changes the network now")
	}
	return func() { f.Close() }, nil
}
