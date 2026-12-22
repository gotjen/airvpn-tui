// Package split finds services and apps for split tunneling, and maps them to
// cgroups that nftables can match.
package split

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

const (
	Off     = "off"
	Exclude = "exclude"
	Include = "include"

	// MaxLevel is the deepest cgroup level that gets an nftables set.
	MaxLevel = 8

	cgroupRoot = "/sys/fs/cgroup"
	dropInRoot = "/run/systemd/system"
	dropInName = "50-airvpn-tui.conf"
	minSystemd = 255
)

var unitName = regexp.MustCompile(`^[A-Za-z0-9:_.\\@-]+\.service$`)

func ValidMode(m string) bool { return m == Off || m == Exclude || m == Include }

// AppsSupported gives the reason if this PC cannot do split tunneling.
func AppsSupported() error {
	if _, err := os.Stat(filepath.Join(cgroupRoot, "cgroup.controllers")); err != nil {
		return errors.New("split tunneling needs cgroup v2")
	}
	return nil
}

// ServicesSupported gives the reason if this PC cannot split services.
func ServicesSupported() error {
	if err := AppsSupported(); err != nil {
		return err
	}
	out, err := exec.Command("systemctl", "--version").Output()
	if err != nil {
		return errors.New("the services list needs systemd")
	}
	f := strings.Fields(string(out))
	if len(f) < 2 {
		return errors.New("the systemd version is unknown")
	}
	v, err := strconv.Atoi(f[1])
	if err != nil || v < minSystemd {
		return fmt.Errorf("the services list needs systemd %d or later, not %s", minSystemd, f[1])
	}
	return nil
}

// Services lists the running system services.
func Services() ([]string, error) {
	out, err := exec.Command("systemctl", "list-units", "--type=service", "--state=running", "--output=json").Output()
	if err != nil {
		return nil, fmt.Errorf("systemctl list-units: %w", err)
	}
	var units []struct {
		Unit string `json:"unit"`
	}
	if err := json.Unmarshal(out, &units); err != nil {
		return nil, fmt.Errorf("systemctl list-units: %w", err)
	}
	var names []string
	for _, u := range units {
		if unitName.MatchString(u.Unit) {
			names = append(names, u.Unit)
		}
	}
	sort.Strings(names)
	return names, nil
}

// App is one running app. Path is its cgroup, relative to the cgroup root.
type App struct {
	Label string `json:"label"`
	Path  string `json:"path"`
}

// Apps lists the running apps of a user.
func Apps(uid int) []App {
	base := fmt.Sprintf("user.slice/user-%d.slice/user@%d.service/app.slice", uid, uid)
	entries, err := os.ReadDir(filepath.Join(cgroupRoot, base))
	if err != nil {
		return nil // No systemd user session.
	}
	var apps []App
	for _, e := range entries {
		if n := e.Name(); e.IsDir() && strings.HasPrefix(n, "app-") {
			apps = append(apps, App{AppLabel(n), filepath.Join(base, n)})
		}
	}
	sort.Slice(apps, func(i, j int) bool { return apps[i].Label < apps[j].Label })
	return apps
}

var hexEscape = regexp.MustCompile(`\\x[0-9a-fA-F]{2}`)

// AppLabel makes a short name from a unit such as
// app-org.kde.konsole-1234.scope or app-flatpak-org.x.Y-12.scope.
func AppLabel(unit string) string {
	s := strings.TrimPrefix(unit, "app-")
	s = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(s, ".scope"), ".service"), ".slice")
	instance := ""
	if i := strings.LastIndexByte(s, '@'); i > 0 {
		s = s[:i]
	} else if i := strings.LastIndexByte(s, '-'); i > 0 {
		if _, err := strconv.Atoi(s[i+1:]); err == nil {
			s, instance = s[:i], " ("+s[i+1:]+")"
		}
	}
	return hexEscape.ReplaceAllStringFunc(s, func(h string) string {
		n, _ := strconv.ParseUint(h[2:], 16, 8) // The pattern permits only hex digits.
		return string(rune(n))
	}) + instance
}

// Cgroup returns the ID and the level of a cgroup path.
func Cgroup(path string) (id uint64, level int, err error) {
	clean := strings.Trim(filepath.Clean("/"+path), "/")
	if clean == "" {
		return 0, 0, errors.New("the root cgroup is not permitted")
	}
	level = strings.Count(clean, "/") + 1
	if level > MaxLevel {
		return 0, 0, fmt.Errorf("cgroup %s is too deep", clean)
	}
	fi, err := os.Lstat(filepath.Join(cgroupRoot, clean))
	if err != nil {
		return 0, 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.IsDir() {
		return 0, 0, fmt.Errorf("%s is not a cgroup", clean)
	}
	return st.Ino, level, nil // The cgroup ID is the inode number.
}

// OwnCgroup returns the cgroup of this process.
func OwnCgroup() (string, error) {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			return strings.TrimSpace(p), nil
		}
	}
	return "", errors.New("this process has no cgroup v2")
}

// ServiceCgroup returns the cgroup of a service and its level. The path is
// empty if the service does not run.
func ServiceCgroup(unit string) (path string, level int, err error) {
	if !unitName.MatchString(unit) {
		return "", 0, fmt.Errorf("invalid service name %q", unit)
	}
	out, err := exec.Command("systemctl", "show", "-p", "ControlGroup", "-p", "Slice", "--", unit).Output()
	if err != nil {
		return "", 0, fmt.Errorf("systemctl show %s: %w", unit, err)
	}
	slice := "system.slice"
	for line := range strings.Lines(string(out)) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch {
		case k == "ControlGroup":
			path = v
		case k == "Slice" && v != "":
			slice = v
		}
	}
	if path != "" {
		return path, strings.Count(strings.Trim(path, "/"), "/") + 1, nil
	}
	return "", sliceLevel(slice) + 1, nil
}

// sliceLevel gives the depth of a slice: a-b.slice is in a.slice.
func sliceLevel(slice string) int {
	if slice == "-.slice" {
		return 0
	}
	return strings.Count(slice, "-") + 1
}

// SyncDropIns makes systemd keep the nftables sets correct after a service
// restart. Units maps each service to its cgroup level. It removes old files.
func SyncDropIns(units map[string]int, table string) error {
	changed, err := removeDropIns(units)
	if err != nil {
		return err
	}
	for unit, level := range units {
		if !unitName.MatchString(unit) {
			return fmt.Errorf("invalid service name %q", unit)
		}
		dir := filepath.Join(dropInRoot, unit+".d")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		text := fmt.Sprintf("[Service]\nNFTSet=cgroup:inet:%s:%s\n", table, SetName(level))
		if err := os.WriteFile(filepath.Join(dir, dropInName), []byte(text), 0o644); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func removeDropIns(keep map[string]int) (changed bool, err error) {
	files, err := filepath.Glob(filepath.Join(dropInRoot, "*.service.d", dropInName))
	if err != nil {
		return false, err
	}
	for _, f := range files {
		dir := filepath.Dir(f)
		if _, ok := keep[strings.TrimSuffix(filepath.Base(dir), ".d")]; ok {
			continue
		}
		if err := os.Remove(f); err != nil {
			return changed, err
		}
		changed = true
		_ = os.Remove(dir) // Fails if other drop-ins use it, which is correct.
	}
	return changed, nil
}

// SetName is the nftables set for one cgroup level.
func SetName(level int) string { return "split_l" + strconv.Itoa(level) }
