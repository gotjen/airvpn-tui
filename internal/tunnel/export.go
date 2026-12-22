package tunnel

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ExportDir is the directory that wg-quick reads.
const ExportDir = "/etc/wireguard"

// ErrExists means that a config with this name exists.
var ErrExists = errors.New("this config exists")

// wg-quick uses the file name as the interface name.
var confName = regexp.MustCompile(`^[a-zA-Z0-9_=+][a-zA-Z0-9_=+.-]{0,14}$`)

func CheckConfName(name string) error {
	if !confName.MatchString(name) {
		return errors.New("use 1 to 15 letters, digits, or _ = + . - (not first)")
	}
	if name == Interface {
		return fmt.Errorf("this tool uses the name %s", Interface)
	}
	return nil
}

// Export writes a config for wg-quick. It does not change the network.
func Export(s Spec, name string, replace bool) error {
	return exportTo(ExportDir, s, name, replace)
}

func exportTo(dir string, s Spec, name string, replace bool) error {
	if err := CheckConfName(name); err != nil {
		return err
	}
	p, err := s.parse()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, name+".conf")
	if _, err := os.Lstat(path); err == nil && !replace {
		return ErrExists
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".airvpn-tui-*") // Mode 0600: it has the private key.
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // Does nothing after the rename.
	_, err = f.WriteString(p.conf(s.Config))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// conf uses only parsed values. wg-quick runs commands from its config as
// root, so no text of the request may go into it unchecked.
func (p parsed) conf(c Config) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# AirVPN server %s, device %s\n[Interface]\n", c.Server, c.Device)
	fmt.Fprintf(&b, "Address = %s\nPrivateKey = %s\nMTU = %d\nDNS = %s\n", list(p.prefixes()), p.private, c.MTU, list(p.dns))
	fmt.Fprintf(&b, "\n[Peer]\nPublicKey = %s\n", p.public)
	if p.preshared != nil {
		fmt.Fprintf(&b, "PresharedKey = %s\n", *p.preshared)
	}
	// Without an IPv6 address, ::/0 still stops IPv6 traffic outside the VPN.
	fmt.Fprintf(&b, "Endpoint = %s\nAllowedIPs = 0.0.0.0/0, ::/0\nPersistentKeepalive = %d\n", p.endpoint, c.Keepalive)
	return b.String()
}

func list[T fmt.Stringer](in []T) string {
	out := make([]string, len(in))
	for i, v := range in {
		out[i] = v.String()
	}
	return strings.Join(out, ", ")
}
