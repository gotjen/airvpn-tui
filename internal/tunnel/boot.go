package tunnel

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// BootFile holds the keys and the last connection for the start at boot.
	// Only root can read it.
	BootFile = "/etc/airvpn-tui/boot.json"

	bootUnit      = "airvpn-tui.service"
	bootUnitFile  = "/etc/systemd/system/" + bootUnit
	tailscaleWait = 20 * time.Second

	unitText = `[Unit]
Description=AirVPN connection (airvpn-tui)
Wants=network-online.target
After=network-online.target systemd-resolved.service tailscaled.service
StartLimitIntervalSec=0

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=%[1]s boot-up
ExecStop=%[1]s boot-down
Restart=on-failure
RestartSec=15

[Install]
WantedBy=multi-user.target
`
)

// BootEnabled is true if the VPN starts at boot.
func BootEnabled() bool { _, err := os.Stat(bootUnitFile); return err == nil }

// EnableBoot starts the VPN at boot with this connection. After that, each
// new connection replaces it.
func EnableBoot(s Spec) error {
	if _, err := s.parse(); err != nil {
		return err
	}
	if !have("systemctl") {
		return errors.New("start at boot needs systemd")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	if err := onlyRootCanChange(exe); err != nil {
		return err
	}
	if err := writeBoot(s); err != nil {
		return err
	}
	if err := os.WriteFile(bootUnitFile, fmt.Appendf(nil, unitText, exe), 0o644); err != nil {
		return err
	}
	if err := errors.Join(run("", "systemctl", "daemon-reload"), run("", "systemctl", "enable", "--quiet", bootUnit)); err != nil {
		return errors.Join(err, DisableBoot())
	}
	return nil
}

// DisableBoot does not change the active connection.
func DisableBoot() error {
	if !BootEnabled() {
		return nil
	}
	err := run("", "systemctl", "disable", "--quiet", bootUnit)
	for _, f := range []string{bootUnitFile, BootFile} {
		if rerr := os.Remove(f); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}
	_ = os.Remove(filepath.Dir(BootFile)) // Fails if it has other files, which is correct.
	return errors.Join(err, run("", "systemctl", "daemon-reload"))
}

// onlyRootCanChange refuses a program in a home directory. root would run it
// at each boot, so a program of the user could get root permission.
func onlyRootCanChange(path string) error {
	for p := path; ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || fi.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("start at boot needs an installed program, because users can change %s; see Installation in the README", p)
		}
		if p == "/" {
			return nil
		}
	}
}

func writeBoot(s Spec) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(BootFile), 0o755); err != nil {
		return err
	}
	tmp := BootFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, BootFile)
}

// BootUp is the start command of the service.
func BootUp() error {
	b, err := os.ReadFile(BootFile)
	if err != nil {
		return err
	}
	var s Spec
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("%s: %w", BootFile, err)
	}
	waitTailscale()
	return Up(s)
}

// waitTailscale gives Tailscale time to connect. Its DNS setting is not
// visible before that.
func waitTailscale() {
	if !have("tailscale") || run("", "systemctl", "is-active", "--quiet", "tailscaled") != nil {
		return
	}
	for end := time.Now().Add(tailscaleWait); time.Now().Before(end); time.Sleep(time.Second) {
		if t := readTailscale(); t.Running || strings.Contains(t.State, "Stopped") || strings.Contains(t.State, "NeedsLogin") {
			return
		}
	}
}
