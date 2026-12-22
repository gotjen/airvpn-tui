package tunnel

import (
	"testing"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func TestParseRejectsBadInput(t *testing.T) {
	key, err := wgtypes.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	good := func() Spec {
		return Spec{Keys{key.String(), key.String(), key.String()}, Config{
			Endpoint: "192.0.2.1:1637", Addresses: []string{"10.0.0.2/32"}, DNS: []string{"10.128.0.1"},
			MTU: 1320, Keepalive: 15, SplitMode: "off"}}
	}
	if _, err := good().parse(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Spec){
		"key":      func(s *Spec) { s.Keys.Private = "x" },
		"endpoint": func(s *Spec) { s.Config.Endpoint = "host.example:1" },
		"address":  func(s *Spec) { s.Config.Addresses = []string{"10.0.0.2; reboot"} },
		"no IPv4":  func(s *Spec) { s.Config.Addresses = []string{"fd00::2/128"} },
		"DNS":      func(s *Spec) { s.Config.DNS = []string{"x"} },
		"MTU":      func(s *Spec) { s.Config.MTU = 10 },
		"mode":     func(s *Spec) { s.Config.SplitMode = "x" },
		"name":     func(s *Spec) { s.Config.Server = "a\x1b[2J" },
	} {
		s := good()
		change(&s)
		if _, err := s.parse(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
