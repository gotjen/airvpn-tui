package tunnel

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func TestExport(t *testing.T) {
	key, err := wgtypes.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	k := key.String()
	s := Spec{Keys{k, k, k}, Config{Server: "Kaveh", Device: "pc", Endpoint: "[2001:db8::1]:1637",
		Addresses: []string{"10.0.0.2/32", "fd00::2/128"}, DNS: []string{"10.128.0.1", "fd00::1"}, MTU: 1320, Keepalive: 15, SplitMode: "off"}}
	dir := filepath.Join(t.TempDir(), "wireguard")
	if err := exportTo(dir, s, "kaveh", false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "kaveh.conf")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := `# AirVPN server Kaveh, device pc
[Interface]
Address = 10.0.0.2/32, fd00::2/128
PrivateKey = KEY
MTU = 1320
DNS = 10.128.0.1, fd00::1

[Peer]
PublicKey = KEY
PresharedKey = KEY
Endpoint = [2001:db8::1]:1637
AllowedIPs = 0.0.0.0/0, ::/0
PersistentKeepalive = 15
`
	if string(got) != strings.ReplaceAll(want, "KEY", k) {
		t.Error("wrong config")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Error("mode", fi.Mode())
	}
	s.Config.MTU = 1400
	if err := exportTo(dir, s, "kaveh", false); !errors.Is(err, ErrExists) {
		t.Error("replaced a file without a question:", err)
	}
	if err := exportTo(dir, s, "kaveh", true); err != nil {
		t.Error(err)
	}
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), "MTU = 1400") {
		t.Error("not replaced")
	}
	if l, _ := os.ReadDir(dir); len(l) != 1 {
		t.Error("temporary files remain", l)
	}
	for _, name := range []string{"", "../x", "a/b", ".x", "-x", "a b", Interface, "sixteen-letters-"} {
		if CheckConfName(name) == nil {
			t.Errorf("accepted the name %q", name)
		}
	}
}
