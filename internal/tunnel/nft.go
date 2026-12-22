package tunnel

import (
	"errors"
	"fmt"
	"net/netip"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"

	"airvpn-tui/internal/split"
)

const (
	nftTable = "airvpn_tui"

	tcpHeaderV4 = 40 // IP and TCP headers.
	tcpHeaderV6 = 60
)

// Destinations that the kill switch permits outside the tunnel.
var localNets = []string{
	"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16",
	"224.0.0.0/4", "255.255.255.255/32",
	"fe80::/10", "fc00::/7", "ff00::/8",
}

type exprs = []expr.Any

func cat(parts ...exprs) exprs {
	var out exprs
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func u32(v uint32) []byte { return binaryutil.NativeEndian.PutUint32(v) }

func ifname(key expr.MetaKey, name string, op expr.CmpOp) exprs {
	b := make([]byte, unix.IFNAMSIZ)
	copy(b, name)
	return exprs{&expr.Meta{Key: key, Register: 1}, &expr.Cmp{Op: op, Register: 1, Data: b}}
}

func oif(name string) exprs    { return ifname(expr.MetaKeyOIFNAME, name, expr.CmpOpEq) }
func notOif(name string) exprs { return ifname(expr.MetaKeyOIFNAME, name, expr.CmpOpNeq) }
func iif(name string) exprs    { return ifname(expr.MetaKeyIIFNAME, name, expr.CmpOpEq) }
func notIif(name string) exprs { return ifname(expr.MetaKeyIIFNAME, name, expr.CmpOpNeq) }

func bits(mask, xor uint32) expr.Any {
	return &expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: u32(mask), Xor: u32(xor)}
}

func markIs(mark, mask uint32) exprs {
	return exprs{&expr.Meta{Key: expr.MetaKeyMARK, Register: 1}, bits(mask, 0),
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: u32(mark)}}
}

func ctMarkIs(mark uint32) exprs {
	return exprs{&expr.Ct{Key: expr.CtKeyMARK, Register: 1}, bits(markMask, 0),
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: u32(mark)}}
}

// setMark changes only our 16 bits, so the Tailscale bits stay correct.
func setMark(mark uint32) exprs {
	return exprs{&expr.Meta{Key: expr.MetaKeyMARK, Register: 1}, bits(^uint32(markMask), mark),
		&expr.Meta{Key: expr.MetaKeyMARK, SourceRegister: true, Register: 1}}
}

func setCtMark(mark uint32) exprs {
	return exprs{&expr.Ct{Key: expr.CtKeyMARK, Register: 1}, bits(^uint32(markMask), mark),
		&expr.Ct{Key: expr.CtKeyMARK, SourceRegister: true, Register: 1}}
}

// addrIn matches the source or destination address with a prefix.
func addrIn(p netip.Prefix, source bool, op expr.CmpOp) exprs {
	family, size, off := byte(unix.NFPROTO_IPV4), uint32(4), uint32(16)
	if source {
		off = 12
	}
	if p.Addr().Is6() {
		family, size, off = unix.NFPROTO_IPV6, 16, 24
		if source {
			off = 8
		}
	}
	mask := make([]byte, size)
	for i := range p.Bits() {
		mask[i/8] |= 0x80 >> (i % 8)
	}
	return exprs{
		&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{family}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: off, Len: size},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: size, Mask: mask, Xor: make([]byte, size)},
		&expr.Cmp{Op: op, Register: 1, Data: p.Masked().Addr().AsSlice()},
	}
}

func verdict(k expr.VerdictKind) exprs { return exprs{&expr.Verdict{Kind: k}} }

var (
	accept = verdict(expr.VerdictAccept)
	drop   = verdict(expr.VerdictDrop)
	masq   = exprs{&expr.Masq{}}
	reject = exprs{&expr.Reject{Type: unix.NFT_REJECT_ICMPX_UNREACH, Code: unix.NFT_REJECT_ICMPX_ADMIN_PROHIBITED}}
)

// clampMSS lowers the TCP segment size to the tunnel MTU. The kernel ignores
// it if the packet already has a smaller value.
func clampMSS(family byte, mss int) exprs {
	return exprs{
		&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{family}},
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_TCP}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 13, Len: 1},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 1, Mask: []byte{0x02}, Xor: []byte{0}},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: []byte{0}},
		&expr.Immediate{Register: 1, Data: binaryutil.BigEndian.PutUint16(uint16(mss))},
		&expr.Exthdr{SourceRegister: 1, Type: 2, Offset: 2, Len: 2, Op: expr.ExthdrOpTcpopt},
	}
}

// applyNft replaces our table in one transaction.
func applyNft(c Config, p parsed, groups map[int][]uint64) error {
	n, err := nftables.New()
	if err != nil {
		return fmt.Errorf("nftables: %w", err)
	}
	t := &nftables.Table{Name: nftTable, Family: nftables.TableFamilyINet}
	n.AddTable(t)
	n.DelTable(t)
	n.AddTable(t)

	chain := func(name string, typ nftables.ChainType, hook *nftables.ChainHook, prio *nftables.ChainPriority) func(...exprs) {
		ch := n.AddChain(&nftables.Chain{Name: name, Table: t, Type: typ, Hooknum: hook, Priority: prio})
		return func(parts ...exprs) { n.AddRule(&nftables.Rule{Table: t, Chain: ch, Exprs: cat(parts...)}) }
	}

	pre := chain("prerouting", nftables.ChainTypeFilter, nftables.ChainHookPrerouting, nftables.ChainPriorityMangle)
	for _, m := range []uint32{markWG, markBypass, markVia} {
		pre(ctMarkIs(m), setMark(m))
	}
	// Nobody on the LAN may send packets to the tunnel address.
	for _, a := range p.prefixes() {
		pre(notIif(Interface), notIif("lo"), addrIn(a, false, expr.CmpOpEq), drop)
	}

	out := chain("output", nftables.ChainTypeRoute, nftables.ChainHookOutput, nftables.ChainPriorityMangle)
	out(markIs(markWG, markMask), setCtMark(markWG), accept)
	if c.SplitMode != split.Off {
		if err := splitRules(n, t, c, groups, out); err != nil {
			return err
		}
	}

	nat := chain("postrouting", nftables.ChainTypeNAT, nftables.ChainHookPostrouting, nftables.ChainPriorityNATSource)
	for _, a := range p.prefixes() {
		nat(oif(Interface), addrIn(a, true, expr.CmpOpNeq), masq)
	}
	nat(markIs(markBypass, markMask), notOif(Interface), notOif("lo"), masq)

	mssIn := chain("mss_in", nftables.ChainTypeFilter, nftables.ChainHookPrerouting, nftables.ChainPriorityFilter)
	mssOut := chain("mss_out", nftables.ChainTypeFilter, nftables.ChainHookPostrouting, nftables.ChainPriorityMangle)
	for fam, header := range map[byte]int{unix.NFPROTO_IPV4: tcpHeaderV4, unix.NFPROTO_IPV6: tcpHeaderV6} {
		mssIn(iif(Interface), clampMSS(fam, c.MTU-header))
		mssOut(oif(Interface), clampMSS(fam, c.MTU-header))
	}

	switch {
	case c.KillSwitch && c.SplitMode == split.Include:
		// Only the listed items must stay in the tunnel. The output hook still
		// sees the interface from before the mark, so check in postrouting.
		post := chain("kill_postrouting", nftables.ChainTypeFilter, nftables.ChainHookPostrouting, nftables.ChainPriorityFilter)
		post(markIs(markVia, markMask), notOif(Interface), notOif("lo"), drop)
	case c.KillSwitch:
		output := chain("kill_output", nftables.ChainTypeFilter, nftables.ChainHookOutput, nftables.ChainPriorityFilter)
		forward := chain("kill_forward", nftables.ChainTypeFilter, nftables.ChainHookForward, nftables.ChainPriorityFilter)
		killSwitch(output, forward)
	}
	if err := n.Flush(); err != nil {
		return fmt.Errorf("nftables: %w", err)
	}
	return nil
}

func splitRules(n *nftables.Conn, t *nftables.Table, c Config, groups map[int][]uint64, out func(...exprs)) error {
	mark := uint32(markBypass)
	if c.SplitMode == split.Include {
		mark = markVia
	}
	for level := 1; level <= split.MaxLevel; level++ {
		set := &nftables.Set{Table: t, Name: split.SetName(level), KeyType: nftables.TypeCGroupV2, KeyByteOrder: binaryutil.NativeEndian}
		if err := n.AddSet(set, elements(groups[level])); err != nil {
			return fmt.Errorf("nftables: %w", err)
		}
		out(exprs{
			&expr.Socket{Key: expr.SocketKeyCgroupv2, Level: uint32(level), Register: 1},
			&expr.Lookup{SourceRegister: 1, SetName: set.Name, SetID: set.ID},
		}, setMark(mark), setCtMark(mark))
	}
	return nil
}

func elements(ids []uint64) []nftables.SetElement {
	var out []nftables.SetElement
	seen := map[uint64]bool{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, nftables.SetElement{Key: binaryutil.NativeEndian.PutUint64(id)})
		}
	}
	return out
}

func killSwitch(output, forward func(...exprs)) {
	for _, rule := range []func(...exprs){output, forward} {
		for _, name := range []string{"lo", Interface, tailscaleIF} {
			rule(oif(name), accept)
		}
		for _, l := range localNets {
			rule(addrIn(netip.MustParsePrefix(l), false, expr.CmpOpEq), accept)
		}
	}
	output(markIs(markWG, markMask), accept)
	output(markIs(markBypass, markMask), accept)
	output(markIs(tailscaleMark, tailscaleMarkMask), accept)
	output(dhcp(), accept)
	output(reject)
	forward(reject)
}

// dhcp matches requests from the DHCP client port 68 to the server port 67.
func dhcp() exprs {
	return exprs{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{unix.IPPROTO_UDP}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 0, Len: 4},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{0, 68, 0, 67}},
	}
}

func addToSet(level int, id uint64) error {
	n, err := nftables.New()
	if err != nil {
		return err
	}
	t := &nftables.Table{Name: nftTable, Family: nftables.TableFamilyINet}
	set, err := n.GetSetByName(t, split.SetName(level))
	if err != nil {
		return fmt.Errorf("nftables: %w", err)
	}
	if err := n.SetAddElements(set, elements([]uint64{id})); err != nil {
		return err
	}
	return n.Flush()
}

func removeNft() error {
	n, err := nftables.New()
	if err != nil {
		return err
	}
	tables, err := n.ListTablesOfFamily(nftables.TableFamilyINet)
	if err != nil {
		return fmt.Errorf("nftables: %w", err)
	}
	for _, t := range tables {
		if t.Name == nftTable {
			n.DelTable(t)
			if err := n.Flush(); err != nil && !errors.Is(err, unix.ENOENT) {
				return fmt.Errorf("nftables: %w", err)
			}
		}
	}
	return nil
}
