package tunnel

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	resolvConf   = "/etc/resolv.conf"
	ourResolv    = "/run/airvpn-tui.resolv.conf"
	tailscaleDNS = "100.100.100.100"

	dnsResolved   = "systemd-resolved"
	dnsResolvconf = "resolvconf"
	dnsFile       = "resolv.conf"
)

func run(stdin, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %s", name, args[0], strings.TrimSpace(string(out)+" "+err.Error()))
	}
	return nil
}

func have(cmd string) bool { _, err := exec.LookPath(cmd); return err == nil }

// resolvedInUse is true if programs get DNS answers from systemd-resolved.
func resolvedInUse() bool {
	if !have("resolvectl") || exec.Command("systemctl", "is-active", "--quiet", "systemd-resolved").Run() != nil {
		return false
	}
	if target, err := filepath.EvalSymlinks(resolvConf); err == nil && strings.HasPrefix(target, "/run/systemd/resolve/") {
		return true
	}
	return strings.Contains(readTrim(resolvConf), "127.0.0.53")
}

func applyDNS(st *State, p parsed) error {
	if st.DNSMethod != "" {
		return nil // The DNS servers do not change between servers.
	}
	ts := readTailscale()
	if ts.AcceptDNS {
		// Save first: this setting stays after a restart of the PC.
		st.AcceptDNS = true
		if err := st.write(); err != nil {
			return err
		}
		if err := run("", "tailscale", "set", "--accept-dns=false"); err != nil {
			return err
		}
	}
	switch {
	case resolvedInUse():
		st.DNSMethod = dnsResolved
	case have("resolvconf"):
		st.DNSMethod = dnsResolvconf
	default:
		st.DNSMethod = dnsFile
	}
	if err := st.write(); err != nil {
		return err
	}
	switch st.DNSMethod {
	case dnsResolved:
		return resolvedDNS(st, p.dns, ts)
	case dnsResolvconf:
		return run(nameservers(p.dns), "resolvconf", "-a", Interface, "-m", "0", "-x")
	}
	return mountDNS(p.dns)
}

func resolvedDNS(st *State, dns []netip.Addr, ts Tailscale) error {
	args := []string{"dns", Interface}
	for _, d := range dns {
		args = append(args, d.String())
	}
	if err := run("", "resolvectl", args...); err != nil {
		return err
	}
	if err := run("", "resolvectl", "domain", Interface, "~."); err != nil {
		return err
	}
	if err := run("", "resolvectl", "default-route", Interface, "yes"); err != nil {
		return err
	}
	if !st.AcceptDNS || ts.Suffix == "" {
		return nil
	}
	st.TailscaleIF = true
	if err := st.write(); err != nil {
		return err
	}
	if err := run("", "resolvectl", "dns", tailscaleIF, tailscaleDNS); err != nil {
		return err
	}
	return run("", "resolvectl", "domain", tailscaleIF, ts.Suffix, "~ts.net")
}

func nameservers(dns []netip.Addr) string {
	var b strings.Builder
	for _, d := range dns {
		fmt.Fprintln(&b, "nameserver", d)
	}
	return b.String()
}

// mountDNS covers /etc/resolv.conf and does not write to it. The original
// file thus comes back after a restart of the PC, whatever happens.
func mountDNS(dns []netip.Addr) error {
	if err := os.WriteFile(ourResolv, []byte(nameservers(dns)), 0o644); err != nil {
		return err
	}
	if err := unix.Mount(ourResolv, resolvConf, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("mount over %s: %w", resolvConf, err)
	}
	return nil
}

func restoreDNS(st *State) error {
	var errs []error
	if !st.FromEarlierBoot() {
		switch st.DNSMethod {
		case dnsResolved:
			if _, err := netlink.LinkByName(Interface); err == nil {
				errs = append(errs, run("", "resolvectl", "revert", Interface))
			}
			if _, err := netlink.LinkByName(tailscaleIF); err == nil && st.TailscaleIF {
				errs = append(errs, run("", "resolvectl", "revert", tailscaleIF))
			}
		case dnsResolvconf:
			errs = append(errs, run("", "resolvconf", "-d", Interface, "-f"))
		case dnsFile:
			if err := unix.Unmount(resolvConf, 0); err != nil && !errors.Is(err, unix.EINVAL) {
				errs = append(errs, fmt.Errorf("unmount %s: %w", resolvConf, err))
			}
			if err := os.Remove(ourResolv); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	if st.AcceptDNS {
		errs = append(errs, run("", "tailscale", "set", "--accept-dns=true"))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	st.DNSMethod, st.AcceptDNS, st.TailscaleIF = "", false, false
	return nil
}

// Tailscale is the part of the Tailscale state that matters here.
type Tailscale struct {
	Installed bool
	Running   bool
	AcceptDNS bool
	Suffix    string
	State     string
	ExitNode  bool // This PC offers itself as an exit node.
}

func readTailscale() Tailscale {
	var t Tailscale
	if t.Installed = have("tailscale"); !t.Installed {
		return t
	}
	var status struct {
		BackendState   string
		MagicDNSSuffix string
		Self           struct{ ExitNodeOption bool }
	}
	if out, err := exec.Command("tailscale", "status", "--json", "--peers=false").Output(); err == nil {
		if json.Unmarshal(out, &status) == nil {
			t.Running, t.Suffix, t.State = status.BackendState == "Running", status.MagicDNSSuffix, status.BackendState
			t.ExitNode = status.Self.ExitNodeOption
		}
	}
	var prefs struct{ CorpDNS bool }
	if out, err := exec.Command("tailscale", "debug", "prefs").Output(); t.Running && err == nil {
		if json.Unmarshal(out, &prefs) == nil {
			t.AcceptDNS = prefs.CorpDNS
		}
	}
	return t
}

// ReadTailscale is for the user interface. It needs no root.
func ReadTailscale() Tailscale { return readTailscale() }
