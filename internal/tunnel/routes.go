package tunnel

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"syscall"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"airvpn-tui/internal/split"
)

const (
	routeTable     = 41820
	ruleProtocol   = 161 // Identifies our rules; dev/deadman.sh uses it too.
	tailscaleTable = 52
	tailscaleIF    = "tailscale0"

	// Marks use the low 16 bits. Tailscale uses bits 16 to 23.
	markWG     = 0xa1c0 // Packets of the tunnel itself.
	markBypass = 0xa1c1 // Split tunnel: outside the VPN.
	markVia    = 0xa1c2 // Split tunnel: through the VPN.
	markMask   = 0xffff

	tailscaleMark     = 0x80000
	tailscaleMarkMask = 0xff0000

	// All priorities are ahead of the Tailscale rules, which start at 5210.
	prioDNS        = 5090
	prioTailscale  = 5100
	prioWG         = 5110
	prioTailnet    = 5120
	prioLocal      = 5130
	prioBypass     = 5132
	prioExitDirect = 5135
	prioTunnel     = 5140
)

var families = []int{unix.AF_INET, unix.AF_INET6}

func bindToTunnel(_, _ string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) { serr = unix.BindToDevice(int(fd), Interface) })
	return errors.Join(err, serr)
}

func hostNet(a netip.Addr) *net.IPNet {
	return &net.IPNet{IP: a.AsSlice(), Mask: net.CIDRMask(a.BitLen(), a.BitLen())}
}

func newRule(family, prio, table int) *netlink.Rule {
	r := netlink.NewRule()
	r.Family, r.Priority, r.Table, r.Protocol = family, prio, table, ruleProtocol
	return r
}

// markRules sends marked packets to the main table only. If that has no
// route, they stop there and do not enter the tunnel.
func markRules(family, prio int, mark, mask uint32) []*netlink.Rule {
	look := newRule(family, prio, unix.RT_TABLE_MAIN)
	look.Mark, look.Mask = mark, &mask
	stop := newRule(family, prio+1, 0)
	stop.Mark, stop.Mask, stop.Type = mark, &mask, unix.RTN_UNREACHABLE
	return []*netlink.Rule{look, stop}
}

func buildRules(c Config, p parsed) []*netlink.Rule {
	var rules []*netlink.Rule
	for _, d := range p.dns {
		f := unix.AF_INET
		if d.Is6() {
			f = unix.AF_INET6
		}
		r := newRule(f, prioDNS, routeTable)
		r.Dst = hostNet(d)
		rules = append(rules, r)
	}
	for _, f := range families {
		rules = append(rules, markRules(f, prioTailscale, tailscaleMark, tailscaleMarkMask)...)
		rules = append(rules, markRules(f, prioWG, markWG, markMask)...)
		// Tailnet and LAN routes stay in use, but not a default route.
		for prio, table := range map[int]int{prioTailnet: tailscaleTable, prioLocal: unix.RT_TABLE_MAIN} {
			r := newRule(f, prio, table)
			r.SuppressPrefixlen = 0
			rules = append(rules, r)
		}
		rules = append(rules, markRules(f, prioBypass, markBypass, markMask)...)
		if c.ExitDirect && !c.KillSwitch {
			r := newRule(f, prioExitDirect, unix.RT_TABLE_MAIN)
			r.IifName = tailscaleIF
			rules = append(rules, r)
		}
		r := newRule(f, prioTunnel, routeTable)
		if c.SplitMode == split.Include {
			mask := uint32(markMask)
			r.Mark, r.Mask = markVia, &mask
		}
		rules = append(rules, r)
	}
	return rules
}

func applyRoutes(c Config, p parsed) error {
	link, err := netlink.LinkByName(Interface)
	if err != nil {
		return err
	}
	for _, f := range families {
		if f == unix.AF_INET6 && !ipv6Enabled() {
			continue
		}
		r := &netlink.Route{Table: routeTable, Family: f, Dst: defaultNet(f)}
		if f == unix.AF_INET || p.v6.IsValid() {
			r.LinkIndex, r.Scope = link.Attrs().Index, netlink.SCOPE_LINK
		} else {
			r.Type = unix.RTN_UNREACHABLE // Block IPv6, so that it cannot leak.
		}
		if err := netlink.RouteReplace(r); err != nil {
			return fmt.Errorf("add route: %w", err)
		}
	}
	old, err := ourRules()
	if err != nil {
		return err
	}
	// Add the new rules first. The old rules then stay active until the end.
	var keep []string
	for _, r := range buildRules(c, p) {
		if r.Family == unix.AF_INET6 && !ipv6Enabled() {
			continue
		}
		if err := netlink.RuleAdd(r); err != nil && !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("add rule %d: %w", r.Priority, err)
		}
		keep = append(keep, ruleID(*r))
	}
	for _, r := range old {
		if !slices.Contains(keep, ruleID(r)) {
			if err := netlink.RuleDel(&r); err != nil {
				return fmt.Errorf("remove rule %d: %w", r.Priority, err)
			}
		}
	}
	return nil
}

// ruleID identifies one of our rules by the fields that can differ.
func ruleID(r netlink.Rule) string {
	return fmt.Sprint(r.Family, r.Priority, r.Mark, r.Dst, r.IifName)
}

func defaultNet(family int) *net.IPNet {
	if family == unix.AF_INET {
		return &net.IPNet{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)}
	}
	return &net.IPNet{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)}
}

func ourRules() ([]netlink.Rule, error) {
	var ours []netlink.Rule
	for _, f := range families {
		rules, err := netlink.RuleList(f)
		if err != nil {
			if f == unix.AF_INET6 {
				continue // No IPv6 in this kernel.
			}
			return nil, fmt.Errorf("list rules: %w", err)
		}
		for _, r := range rules {
			if r.Protocol == ruleProtocol {
				r.Family = f
				ours = append(ours, r)
			}
		}
	}
	return ours, nil
}

func removeRoutes() error {
	rules, err := ourRules()
	errs := []error{err}
	for _, r := range rules {
		if err := netlink.RuleDel(&r); err != nil {
			errs = append(errs, fmt.Errorf("remove rule %d: %w", r.Priority, err))
		}
	}
	for _, f := range families {
		routes, err := netlink.RouteListFiltered(f, &netlink.Route{Table: routeTable}, netlink.RT_FILTER_TABLE)
		if err != nil {
			continue // The table does not exist.
		}
		for _, r := range routes {
			if err := netlink.RouteDel(&r); err != nil {
				errs = append(errs, fmt.Errorf("remove route: %w", err))
			}
		}
	}
	return errors.Join(errs...)
}

// otherVPN gives an error if a different VPN already takes all traffic.
func otherVPN() error {
	for _, probe := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		routes, err := netlink.RouteGet(net.ParseIP(probe))
		if err != nil || len(routes) == 0 {
			continue // No route for this IP version.
		}
		link, err := netlink.LinkByIndex(routes[0].LinkIndex)
		if err != nil {
			continue
		}
		name := link.Attrs().Name
		if name == tailscaleIF {
			return errors.New("this PC uses a Tailscale exit node; stop that first (tailscale set --exit-node=)")
		}
		switch link.Type() {
		case "wireguard", "tun", "tuntap", "ppp":
			if name != Interface {
				return fmt.Errorf("a different VPN is active on %s; stop that first", name)
			}
		}
	}
	return nil
}
