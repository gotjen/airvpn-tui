package tunnel

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vishvananda/netlink"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"airvpn-tui/internal/split"
)

const (
	handshakePoll   = 200 * time.Millisecond
	validMarkSysctl = "/proc/sys/net/ipv4/conf/all/src_valid_mark"
)

var handshakeTimeout = 10 * time.Second // The tests use less.

// ErrNoHandshake means that the server did not answer.
var ErrNoHandshake = errors.New("the server did not answer (no WireGuard handshake)")

// Up connects, changes the server, or applies new options. If a new connection
// fails, it removes everything that it added.
func Up(s Spec) error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	if !ipv6Enabled() {
		s.Config.Addresses = slices.DeleteFunc(slices.Clone(s.Config.Addresses), func(a string) bool {
			return strings.Contains(a, ":")
		})
	}
	p, err := s.parse()
	if err != nil {
		return err
	}
	st, err := ReadState()
	if err != nil {
		return err
	}
	_, linkErr := netlink.LinkByName(Interface)
	if st != nil && (linkErr != nil || st.FromEarlierBoot() || !slices.Equal(st.Config.Addresses, s.Config.Addresses)) {
		if err := down(); err != nil {
			return fmt.Errorf("cannot remove the earlier connection: %w", err)
		}
		st = nil
	}
	if st != nil {
		err = change(st, s, p)
	} else {
		err = connect(s, p)
	}
	if err == nil && BootEnabled() {
		// The start at boot uses the last connection.
		if err := writeBoot(s); err != nil {
			return fmt.Errorf("the VPN is on, but the start at boot keeps the old connection: %w", err)
		}
	}
	return err
}

func connect(s Spec, p parsed) (err error) {
	if err := otherVPN(); err != nil {
		return err
	}
	// Clean up parts that remain from an interrupted run.
	if err := down(); err != nil {
		return err
	}
	link := &netlink.Wireguard{LinkAttrs: netlink.LinkAttrs{Name: Interface, MTU: s.Config.MTU}}
	if err := netlink.LinkAdd(link); err != nil {
		return fmt.Errorf("add %s (is WireGuard in the kernel?): %w", Interface, err)
	}
	st := &State{Config: s.Config, Since: time.Now(), Boot: currentBoot()}
	defer func() {
		if err != nil {
			if derr := down(); derr != nil {
				err = fmt.Errorf("%w; cleanup: %w", err, derr)
			}
		}
	}()
	if err := st.write(); err != nil {
		return err
	}
	for _, pre := range p.prefixes() {
		addr, err := netlink.ParseAddr(pre.String())
		if err != nil {
			return err
		}
		if err := netlink.AddrAdd(link, addr); err != nil {
			return fmt.Errorf("add address %s: %w", pre, err)
		}
	}
	if err := setPeer(p, s.Config.Keepalive); err != nil {
		return err
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("start %s: %w", Interface, err)
	}
	// Test the server before any route or DNS change.
	if err := waitHandshake(); err != nil {
		return err
	}
	return apply(st, p)
}

// change keeps the interface and routes, so no traffic leaves the tunnel.
func change(st *State, s Spec, p parsed) error {
	old := st.Config
	link, err := netlink.LinkByName(Interface)
	if err != nil {
		return err
	}
	if old.Endpoint != s.Config.Endpoint || old.Keepalive != s.Config.Keepalive {
		if err := changePeer(p, s.Config.Keepalive); err != nil {
			return err
		}
		if old.Endpoint != s.Config.Endpoint {
			st.Since = time.Now()
		}
	}
	if err := netlink.LinkSetMTU(link, s.Config.MTU); err != nil {
		return fmt.Errorf("set MTU: %w", err)
	}
	st.Config = s.Config
	return apply(st, p)
}

// changePeer goes back to the earlier server if the new one does not answer.
func changePeer(p parsed, keepalive int) error {
	wg, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer wg.Close()
	dev, err := wg.Device(Interface)
	if err != nil {
		return err
	}
	if err := setPeer(p, keepalive); err != nil {
		return err
	}
	err = waitHandshake()
	if err == nil || len(dev.Peers) != 1 {
		return err
	}
	old := dev.Peers[0]
	rerr := wg.ConfigureDevice(Interface, wgtypes.Config{ReplacePeers: true, Peers: []wgtypes.PeerConfig{{
		PublicKey: old.PublicKey, PresharedKey: &old.PresharedKey, Endpoint: old.Endpoint,
		PersistentKeepaliveInterval: &old.PersistentKeepaliveInterval, AllowedIPs: old.AllowedIPs,
	}}})
	if rerr != nil {
		return fmt.Errorf("%w; cannot go back to the earlier server: %w", err, rerr)
	}
	return fmt.Errorf("%w; the earlier server stays in use", err)
}

func setPeer(p parsed, keepalive int) error {
	wg, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer wg.Close()
	mark, interval := markWG, time.Duration(keepalive)*time.Second
	if keepalive == 0 {
		interval = 0
	}
	err = wg.ConfigureDevice(Interface, wgtypes.Config{
		PrivateKey:   &p.private,
		FirewallMark: &mark,
		ReplacePeers: true,
		Peers: []wgtypes.PeerConfig{{
			PublicKey:                   p.public,
			PresharedKey:                p.preshared,
			Endpoint:                    p.endpoint,
			PersistentKeepaliveInterval: &interval,
			AllowedIPs: []net.IPNet{
				{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)},
				{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)},
			},
		}},
	})
	if err != nil {
		return fmt.Errorf("configure WireGuard: %w", err)
	}
	return nil
}

func lastHandshake() (time.Time, error) {
	wg, err := wgctrl.New()
	if err != nil {
		return time.Time{}, err
	}
	defer wg.Close()
	dev, err := wg.Device(Interface)
	if err != nil {
		return time.Time{}, err
	}
	if len(dev.Peers) == 0 {
		return time.Time{}, nil
	}
	return dev.Peers[0].LastHandshakeTime, nil
}

func waitHandshake() error {
	// A packet to the tunnel starts the handshake, also without keepalive.
	poke()
	for end := time.Now().Add(handshakeTimeout); time.Now().Before(end); time.Sleep(handshakePoll) {
		t, err := lastHandshake()
		if err != nil {
			return err
		}
		if !t.IsZero() {
			return nil
		}
	}
	return ErrNoHandshake
}

func poke() {
	d := net.Dialer{Control: bindToTunnel}
	if c, err := d.Dial("udp4", "10.128.0.1:9"); err == nil {
		_, _ = c.Write([]byte{0}) // Only the attempt matters.
		c.Close()
	}
}

// apply sets nftables, routes, rules and DNS. It is safe to call again.
func apply(st *State, p parsed) error {
	c := st.Config
	units := map[string]int{}
	groups := map[int][]uint64{}
	if c.SplitMode != split.Off {
		if err := split.AppsSupported(); err != nil {
			return err
		}
		if err := collectGroups(st, units, groups); err != nil {
			return err
		}
	}
	if err := setValidMark(st); err != nil {
		return err
	}
	if err := applyNft(c, p, groups); err != nil {
		return err
	}
	if err := split.SyncDropIns(units, nftTable); err != nil {
		return err
	}
	if err := applyRoutes(c, p); err != nil {
		return err
	}
	st.Warnings = nil
	// In include mode only the listed items use the VPN. The system resolver
	// serves all programs, so its DNS servers stay as they are.
	if c.SplitMode == split.Include {
		if err := restoreDNS(st); err != nil {
			return err
		}
		st.Warnings = append(st.Warnings, "DNS requests do not use the VPN in include mode")
	} else if err := applyDNS(st, p); err != nil {
		return err
	}
	return st.write()
}

func collectGroups(st *State, units map[string]int, groups map[int][]uint64) error {
	for _, u := range st.Config.Services {
		path, level, err := split.ServiceCgroup(u)
		if err != nil {
			return err
		}
		if level > split.MaxLevel {
			return fmt.Errorf("the cgroup of %s is too deep", u)
		}
		units[u] = level
		if path == "" {
			continue // Not running. systemd adds it at the start.
		}
		if id, l, err := split.Cgroup(path); err == nil {
			groups[l] = append(groups[l], id)
		}
	}
	// An app that stopped has no cgroup, so drop it.
	st.Config.Apps = slices.DeleteFunc(slices.Clone(st.Config.Apps), func(a split.App) bool {
		id, l, err := split.Cgroup(a.Path)
		if err == nil {
			groups[l] = append(groups[l], id)
		}
		return err != nil
	})
	st.RunScopes = slices.DeleteFunc(slices.Clone(st.RunScopes), func(path string) bool {
		id, l, err := split.Cgroup(path)
		if err == nil {
			groups[l] = append(groups[l], id)
		}
		return err != nil
	})
	return nil
}

// AddScope puts one cgroup under the split tunnel rule (the run command).
func AddScope(path string) error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := ReadState()
	if err != nil {
		return err
	}
	if st == nil || st.FromEarlierBoot() {
		return errors.New("the VPN is off")
	}
	if st.Config.SplitMode == split.Off {
		return errors.New("split tunneling is off")
	}
	id, level, err := split.Cgroup(path)
	if err != nil {
		return err
	}
	if err := addToSet(level, id); err != nil {
		return err
	}
	st.RunScopes = append(st.RunScopes, path)
	return st.write()
}

// Down removes all changes. It continues after an error, to restore as much
// as possible. It is safe to call when nothing is active.
func Down() error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	return down()
}

func down() error {
	st, err := ReadState()
	var errs []error
	if err != nil {
		errs = append(errs, err)
	}
	if st != nil {
		errs = append(errs, restoreDNS(st))
	}
	errs = append(errs, removeRoutes())
	if link, err := netlink.LinkByName(Interface); err == nil {
		if err := netlink.LinkDel(link); err != nil {
			errs = append(errs, fmt.Errorf("remove %s: %w", Interface, err))
		}
	}
	errs = append(errs, removeNft(), split.SyncDropIns(nil, nftTable))
	if st != nil && st.ValidMark && !st.FromEarlierBoot() {
		errs = append(errs, os.WriteFile(validMarkSysctl, []byte("0"), 0o644))
	}
	if err := errors.Join(errs...); err != nil {
		return err // Keep the state, so that a second try can restore the rest.
	}
	if err := os.Remove(stateFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// setValidMark lets strict reverse path filters see our packet marks.
func setValidMark(st *State) error {
	files, err := filepath.Glob("/proc/sys/net/ipv4/conf/*/rp_filter")
	if err != nil {
		return err
	}
	strict := slices.ContainsFunc(files, func(f string) bool { return readTrim(f) == "1" })
	if !strict || readTrim(validMarkSysctl) != "0" {
		return nil
	}
	if err := os.WriteFile(validMarkSysctl, []byte("1"), 0o644); err != nil {
		return err
	}
	st.ValidMark = true
	return st.write()
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func ipv6Enabled() bool {
	return readTrim("/proc/sys/net/ipv6/conf/all/disable_ipv6") == "0"
}

// Status is what the user interface shows. Reading it needs no root, except
// for the handshake.
type Status struct {
	State     *State    `json:"state"`
	Up        bool      `json:"up"`
	Stale     bool      `json:"stale"`
	Boot      bool      `json:"boot"`
	RX        uint64    `json:"rx"`
	TX        uint64    `json:"tx"`
	Handshake time.Time `json:"handshake"`
}

func ReadStatus() (Status, error) {
	st, err := ReadState()
	if err != nil {
		return Status{}, err
	}
	s := Status{State: st, Boot: BootEnabled()}
	link, err := netlink.LinkByName(Interface)
	s.Up = err == nil && st != nil && !st.FromEarlierBoot()
	s.Stale = st != nil && !s.Up
	if !s.Up {
		return s, nil
	}
	if stats := link.Attrs().Statistics; stats != nil {
		s.RX, s.TX = stats.RxBytes, stats.TxBytes
	}
	if os.Geteuid() == 0 {
		s.Handshake, err = lastHandshake()
	}
	return s, err
}
