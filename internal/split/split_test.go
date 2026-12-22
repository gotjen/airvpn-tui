package split

import "testing"

func TestAppLabel(t *testing.T) {
	for in, want := range map[string]string{
		"app-org.kde.konsole-1234.scope":           "org.kde.konsole (1234)",
		`app-firefox\x2desr@abcdef.service`:        "firefox-esr",
		"app-flatpak-org.signal.Signal-77.scope":   "flatpak-org.signal.Signal (77)",
		"app-gnome-org.gnome.Terminal-notes.scope": "gnome-org.gnome.Terminal-notes",
	} {
		if got := AppLabel(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestCgroupRejectsBadPaths(t *testing.T) {
	for _, p := range []string{"", "/", "../..", "no/such/group", "a/b/c/d/e/f/g/h/i"} {
		if _, _, err := Cgroup(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestSliceLevel(t *testing.T) {
	for in, want := range map[string]int{"-.slice": 0, "system.slice": 1, "system-cups.slice": 2} {
		if got := sliceLevel(in); got != want {
			t.Errorf("%s: %d", in, got)
		}
	}
}

func TestServiceNameIsChecked(t *testing.T) {
	for _, u := range []string{"../x.service", "a b.service", "x.timer", "-h"} {
		if _, _, err := ServiceCgroup(u); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
}
