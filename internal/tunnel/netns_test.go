//go:build netns

// These tests change the network. Run them only with dev/test-netns.sh,
// which starts a container without access to the network of this PC.
package tunnel

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"airvpn-tui/internal/split"
)

const (
	lanClient, lanServer = "10.9.0.2", "10.9.0.1"
	tunClient            = "10.175.0.2"
	internet4            = "203.0.113.1"
	internet6            = "2001:db8::1"
	testCgroup           = "airtest"
)

var spec Spec

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func TestMain(m *testing.M) {
	if target := os.Getenv("DIAL"); target != "" { // Child process in a cgroup.
		fmt.Print(dial(target))
		os.Exit(0)
	}
	if os.Getenv("AIRVPN_NETNS_TEST") != "1" {
		fmt.Println("run dev/test-netns.sh")
		os.Exit(1)
	}
	handshakeTimeout = 2 * time.Second // The test server is local.
	setup()
	os.Exit(m.Run())
}

func addr(h *netlink.Handle, link, cidr string) {
	l, err := h.LinkByName(link)
	must(err)
	a, err := netlink.ParseAddr(cidr)
	must(err)
	a.Flags = unix.IFA_F_NODAD
	must(h.AddrAdd(l, a))
	must(h.LinkSetUp(l))
}

func setup() {
	runtime.LockOSThread()
	client, err := netns.Get()
	must(err)
	server, err := netns.New()
	must(err)
	sh, err := netlink.NewHandleAt(server)
	must(err)
	must(netns.Set(client))
	ch, err := netlink.NewHandle()
	must(err)
	must(ch.LinkAdd(&netlink.Veth{LinkAttrs: netlink.LinkAttrs{Name: "veth0"}, PeerName: "veth1"}))
	peer, err := ch.LinkByName("veth1")
	must(err)
	must(ch.LinkSetNsFd(peer, int(server)))
	addr(ch, "veth0", lanClient+"/24")
	addr(ch, "veth0", "fd09::2/64")
	addr(sh, "veth1", lanServer+"/24")
	addr(sh, "veth1", "fd09::1/64")
	addr(sh, "lo", internet4+"/32")
	addr(sh, "lo", internet6+"/128")
	for _, gw := range []string{lanServer, "fd09::1"} {
		must(ch.RouteAdd(&netlink.Route{Gw: net.ParseIP(gw)}))
	}

	ck, err := wgtypes.GeneratePrivateKey()
	must(err)
	sk, err := wgtypes.GeneratePrivateKey()
	must(err)
	psk, err := wgtypes.GenerateKey()
	must(err)
	must(netns.Set(server))
	must(sh.LinkAdd(&netlink.Wireguard{LinkAttrs: netlink.LinkAttrs{Name: "wgs", MTU: 1320}}))
	wg, err := wgctrl.New()
	must(err)
	port := 1637
	must(wg.ConfigureDevice("wgs", wgtypes.Config{PrivateKey: &sk, ListenPort: &port, Peers: []wgtypes.PeerConfig{{
		PublicKey: ck.PublicKey(), PresharedKey: &psk,
		AllowedIPs: []net.IPNet{*mustNet(tunClient + "/32"), *mustNet("fd7d::2/128")},
	}}}))
	addr(sh, "wgs", "10.128.0.1/24")
	addr(sh, "wgs", "fd7d::1/64")
	l, _ := sh.LinkByName("wgs")
	must(sh.RouteAdd(&netlink.Route{LinkIndex: l.Attrs().Index, Dst: mustNet("10.175.0.0/24")}))
	for _, a := range []string{"0.0.0.0:80", "[::]:81"} {
		ln, err := net.Listen("tcp", a)
		must(err)
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
				fmt.Fprint(c, host)
				c.Close()
			}
		}()
	}
	must(netns.Set(client))
	runtime.UnlockOSThread()

	spec = Spec{
		Keys: Keys{ck.String(), psk.String(), sk.PublicKey().String()},
		Config: Config{Server: "Test", Endpoint: lanServer + ":1637", MTU: 1320, Keepalive: 15, SplitMode: split.Off,
			Addresses: []string{tunClient + "/32", "fd7d::2/128"}, DNS: []string{"10.128.0.1", "fd7d::1"}},
	}
}

func mustNet(s string) *net.IPNet { _, n, err := net.ParseCIDR(s); must(err); return n }

// dial returns the source address that the server sees, or "blocked".
func dial(target string) string {
	c, err := net.DialTimeout("tcp", target, time.Second)
	if err != nil {
		return "blocked"
	}
	defer c.Close()
	b, _ := io.ReadAll(c)
	return strings.TrimPrefix(string(b), "::ffff:")
}

func want(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %s, want %s", what, got, want)
	}
}

func snapshot(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	for _, f := range families {
		rules, err := netlink.RuleList(f)
		must(err)
		routes, err := netlink.RouteListFiltered(f, &netlink.Route{}, 0)
		must(err)
		fmt.Fprintln(&b, rules, len(routes))
	}
	links, err := netlink.LinkList()
	must(err)
	for _, l := range links {
		fmt.Fprintln(&b, l.Attrs().Name)
	}
	resolv, err := os.ReadFile(resolvConf)
	must(err)
	_, stateErr := os.Stat(stateFile)
	fmt.Fprintln(&b, string(resolv), errors.Is(stateErr, os.ErrNotExist))
	return b.String()
}

func start(t *testing.T, s Spec) {
	t.Helper()
	before := snapshot(t)
	t.Cleanup(func() {
		if err := Down(); err != nil {
			t.Error("Down:", err)
		}
		if after := snapshot(t); after != before {
			t.Errorf("Down did not restore everything.\nbefore: %s\nafter: %s", before, after)
		}
		want(t, "after Down", dial(internet4+":80"), lanClient)
	})
	if err := Up(s); err != nil {
		t.Fatal("Up:", err)
	}
}

func TestAllTrafficUsesTunnel(t *testing.T) {
	want(t, "before", dial(internet4+":80"), lanClient)
	start(t, spec)
	want(t, "IPv4", dial(internet4+":80"), tunClient)
	want(t, "IPv6", dial("["+internet6+"]:81"), "fd7d::2")
	want(t, "LAN", dial(lanServer+":80"), lanClient)
	if got := readTrim(resolvConf); !strings.HasPrefix(got, "nameserver 10.128.0.1") {
		t.Errorf("resolv.conf: %s", got)
	}
	s, err := ReadStatus()
	if err != nil || !s.Up || s.Handshake.IsZero() || s.RX == 0 {
		t.Errorf("status %+v %v", s, err)
	}
}

func TestUpAgainKeepsRules(t *testing.T) {
	start(t, spec)
	first, _ := ourRules()
	s := spec
	s.Config.MTU = 1300
	if err := Up(s); err != nil {
		t.Fatal(err)
	}
	second, _ := ourRules()
	if len(first) == 0 || len(first) != len(second) {
		t.Errorf("%d rules, then %d", len(first), len(second))
	}
	want(t, "IPv4", dial(internet4+":80"), tunClient)
}

func TestIPv4OnlyBlocksIPv6(t *testing.T) {
	s := spec
	s.Config.Addresses, s.Config.DNS = s.Config.Addresses[:1], s.Config.DNS[:1]
	start(t, s)
	want(t, "IPv6", dial("["+internet6+"]:81"), "blocked")
	want(t, "IPv4", dial(internet4+":80"), tunClient)
}

func TestKillSwitchWithoutInterface(t *testing.T) {
	s := spec
	s.Config.KillSwitch = true
	start(t, s)
	want(t, "tunnel", dial(internet4+":80"), tunClient)
	l, err := netlink.LinkByName(Interface)
	must(err)
	must(netlink.LinkDel(l))
	want(t, "IPv4 without interface", dial(internet4+":80"), "blocked")
	want(t, "IPv6 without interface", dial("["+internet6+"]:81"), "blocked")
	want(t, "LAN", dial(lanServer+":80"), lanClient)
}

func TestNoAnswerChangesNothing(t *testing.T) {
	before := snapshot(t)
	s := spec
	s.Config.Endpoint = lanServer + ":9999"
	if err := Up(s); !errors.Is(err, ErrNoHandshake) {
		t.Fatal(err)
	}
	if after := snapshot(t); after != before {
		t.Errorf("before: %s\nafter: %s", before, after)
	}
}

func TestFailedChangeKeepsServer(t *testing.T) {
	start(t, spec)
	s := spec
	s.Config.Endpoint = lanServer + ":9999"
	if err := Up(s); !errors.Is(err, ErrNoHandshake) {
		t.Fatal(err)
	}
	want(t, "earlier server", dial(internet4+":80"), tunClient)
	st, _ := ReadState()
	want(t, "state", st.Config.Endpoint, spec.Config.Endpoint)
}

func TestOtherVPNStopsConnect(t *testing.T) {
	l := &netlink.Wireguard{LinkAttrs: netlink.LinkAttrs{Name: "other0"}}
	must(netlink.LinkAdd(l))
	defer netlink.LinkDel(l)
	must(netlink.LinkSetUp(l))
	must(netlink.RouteAdd(&netlink.Route{LinkIndex: l.Attrs().Index, Dst: mustNet("0.0.0.0/1")}))
	if err := Up(spec); err == nil || !strings.Contains(err.Error(), "other0") {
		t.Fatal(err)
	}
}

// dialInCgroup connects from a process in the test cgroup.
func dialInCgroup(t *testing.T, target string) string {
	t.Helper()
	dir, err := os.Open("/sys/fs/cgroup/" + testCgroup)
	must(err)
	defer dir.Close()
	cmd := exec.Command("/proc/self/exe")
	cmd.Env = []string{"DIAL=" + target}
	cmd.SysProcAttr = &unix.SysProcAttr{UseCgroupFD: true, CgroupFD: int(dir.Fd())}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	return string(out)
}

func TestSplitTunnel(t *testing.T) {
	must(os.MkdirAll("/sys/fs/cgroup/"+testCgroup, 0o755))
	for _, tc := range []struct {
		mode               string
		kill               bool
		listed, other      string
		listed6            string
		listedWithoutIface string
	}{
		{split.Exclude, false, lanClient, tunClient, "fd09::2", lanClient},
		{split.Exclude, true, lanClient, tunClient, "fd09::2", lanClient},
		{split.Include, false, tunClient, lanClient, "fd7d::2", lanClient},
		{split.Include, true, tunClient, lanClient, "fd7d::2", "blocked"},
	} {
		t.Run(fmt.Sprint(tc.mode, " kill=", tc.kill), func(t *testing.T) {
			s := spec
			s.Config.SplitMode, s.Config.KillSwitch = tc.mode, tc.kill
			s.Config.Apps = []split.App{{Label: "x", Path: testCgroup}, {Label: "gone", Path: "no/longer/there"}}
			start(t, s)
			want(t, "listed", dialInCgroup(t, internet4+":80"), tc.listed)
			want(t, "listed IPv6", dialInCgroup(t, "["+internet6+"]:81"), tc.listed6)
			want(t, "other", dial(internet4+":80"), tc.other)
			l, err := netlink.LinkByName(Interface)
			must(err)
			must(netlink.LinkDel(l))
			want(t, "listed without interface", dialInCgroup(t, internet4+":80"), tc.listedWithoutIface)
		})
	}
}

func TestAddScope(t *testing.T) {
	must(os.MkdirAll("/sys/fs/cgroup/"+testCgroup, 0o755))
	if AddScope(testCgroup) == nil {
		t.Error("accepted while the VPN is off")
	}
	s := spec
	s.Config.SplitMode = split.Exclude
	start(t, s)
	want(t, "before", dialInCgroup(t, internet4+":80"), tunClient)
	if err := AddScope(testCgroup); err != nil {
		t.Fatal(err)
	}
	want(t, "after", dialInCgroup(t, internet4+":80"), lanClient)
	// New options must not drop the scope.
	if err := Up(s); err != nil {
		t.Fatal(err)
	}
	want(t, "after new options", dialInCgroup(t, internet4+":80"), lanClient)
}
