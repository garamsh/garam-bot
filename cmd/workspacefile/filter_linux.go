package main

import (
	"encoding/binary"
	"fmt"
	"net/netip"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

// installFilter writes the nftables table of that name into the caller's network namespace,
// replacing one it already holds, in one transaction. Out of the namespace go loopback and any IPv4
// address that is in none of the prefixes; no IPv6 does. Into it come loopback and the replies to
// what went out.
//
// The filter is a packet filter and not a set of routes: Linux sends a packet of a socket bound to
// an interface as to a neighbor when no route admits it, and a socket needs no privilege to be bound.
func installFilter(name string, refused []netip.Prefix) error {
	conn, err := nftables.New()
	if err != nil {
		return fmt.Errorf("reach nftables: %w", err)
	}
	table := filterTable(conn, name)
	output := outputChain(conn, table)
	rule := func(chain *nftables.Chain, exprs ...expr.Any) {
		conn.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: exprs})
	}
	rule(output, append(onLoopback(expr.MetaKeyOIFNAME), accept())...)
	rule(output, append(ofFamily(unix.NFPROTO_IPV6), refuse())...)
	for _, prefix := range refused {
		rule(output, append(append(ofFamily(unix.NFPROTO_IPV4), destPrefix(prefix)...), refuse())...)
	}
	inputChain(conn, table)

	if err := conn.Flush(); err != nil {
		return fmt.Errorf("install the filter %s: %w", name, err)
	}

	return nil
}

// installAllowFilter writes the nftables table of that name into the caller's network namespace,
// replacing one it already holds, in one transaction. Out of the namespace go loopback, a DNS query
// to one of the resolvers on port 53, and each rule's destination — its IPv4 prefix, its protocol
// and its ports, every port where it names none; everything else, IPv6 included, is refused. It is
// the filter of a workspace whose egress is narrowed to the rules its spec names (interface 3's
// NET-1).
func installAllowFilter(name string, rules []permitRule, dns []netip.Addr) error {
	conn, err := nftables.New()
	if err != nil {
		return fmt.Errorf("reach nftables: %w", err)
	}
	table := filterTable(conn, name)
	output := outputChain(conn, table)
	rule := func(exprs ...expr.Any) {
		conn.AddRule(&nftables.Rule{Table: table, Chain: output, Exprs: exprs})
	}
	rule(append(onLoopback(expr.MetaKeyOIFNAME), accept())...)
	for _, resolver := range dns {
		if !resolver.Is4() {
			continue
		}
		rule(append(append(append(ofFamily(unix.NFPROTO_IPV4), destPrefix(netip.PrefixFrom(resolver, resolver.BitLen()))...), destPortRange(portRange{first: 53, last: 53})...), accept())...)
	}
	for _, r := range rules {
		matched := append(append(ofFamily(unix.NFPROTO_IPV4), destPrefix(r.prefix)...), l4proto(r.proto)...)
		if len(r.ports) == 0 {
			rule(append(matched, accept())...)
			continue
		}
		for _, ports := range r.ports {
			rule(append(append(matched, destPortRange(ports)...), accept())...)
		}
	}
	rule(refuse())
	inputChain(conn, table)

	if err := conn.Flush(); err != nil {
		return fmt.Errorf("install the filter %s: %w", name, err)
	}

	return nil
}

// filterTable makes the table name, replacing one the namespace already holds: adding before
// deleting makes the delete succeed on a namespace that holds no such table.
func filterTable(conn *nftables.Conn, name string) *nftables.Table {
	table := &nftables.Table{Name: name, Family: nftables.TableFamilyINet}
	conn.AddTable(table)
	conn.DelTable(table)
	conn.AddTable(table)

	return table
}

// outputChain is the chain a filter's rules go in, accepting whatever a rule does not refuse.
func outputChain(conn *nftables.Conn, table *nftables.Table) *nftables.Chain {
	accept := nftables.ChainPolicyAccept

	return conn.AddChain(&nftables.Chain{Name: "output", Table: table, Type: nftables.ChainTypeFilter, Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityFilter, Policy: &accept})
}

// inputChain is the same in every filter: loopback and the replies to what went out come in, and
// nothing else does.
func inputChain(conn *nftables.Conn, table *nftables.Table) *nftables.Chain {
	drop := nftables.ChainPolicyDrop
	input := conn.AddChain(&nftables.Chain{Name: "input", Table: table, Type: nftables.ChainTypeFilter, Hooknum: nftables.ChainHookInput, Priority: nftables.ChainPriorityFilter, Policy: &drop})
	conn.AddRule(&nftables.Rule{Table: table, Chain: input, Exprs: append(onLoopback(expr.MetaKeyIIFNAME), accept())})
	conn.AddRule(&nftables.Rule{Table: table, Chain: input, Exprs: []expr.Any{
		&expr.Ct{Register: 1, Key: expr.CtKeySTATE},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: nativeUint32(expr.CtStateBitESTABLISHED | expr.CtStateBitRELATED), Xor: nativeUint32(0)},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: nativeUint32(0)},
		&expr.Verdict{Kind: expr.VerdictAccept},
	}})

	return input
}

func onLoopback(key expr.MetaKey) []expr.Any {
	name := make([]byte, unix.IFNAMSIZ)
	copy(name, "lo")

	return []expr.Any{&expr.Meta{Key: key, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: name}}
}

func ofFamily(family byte) []expr.Any {
	return []expr.Any{&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{family}}}
}

// destPrefix matches the IPv4 destination address of a packet against prefix.
func destPrefix(prefix netip.Prefix) []expr.Any {
	mask := [4]byte{}
	for i := range prefix.Bits() {
		mask[i/8] |= 0x80 >> (i % 8)
	}
	address := prefix.Masked().Addr().As4()

	return []expr.Any{
		// The destination address, at its offset in the IPv4 header.
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: mask[:], Xor: []byte{0, 0, 0, 0}},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: address[:]},
	}
}

// l4proto matches a packet's transport protocol.
func l4proto(proto string) []expr.Any {
	number := byte(unix.IPPROTO_TCP)
	if proto == "udp" {
		number = unix.IPPROTO_UDP
	}

	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{number}},
	}
}

// destPortRange matches the transport destination port of a packet against a range, one port where
// first and last are equal.
func destPortRange(r portRange) []expr.Any {
	load := &expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2}
	if r.first == r.last {
		return []expr.Any{load, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binary.BigEndian.AppendUint16(nil, r.first)}}
	}

	return []expr.Any{
		load,
		&expr.Cmp{Op: expr.CmpOpGte, Register: 1, Data: binary.BigEndian.AppendUint16(nil, r.first)},
		&expr.Cmp{Op: expr.CmpOpLte, Register: 1, Data: binary.BigEndian.AppendUint16(nil, r.last)},
	}
}

// accept answers that the destination is allowed.
func accept() expr.Any {
	return &expr.Verdict{Kind: expr.VerdictAccept}
}

// refuse answers the sender that the destination is prohibited, so a connect fails at once.
func refuse() expr.Any {
	return &expr.Reject{Type: unix.NFT_REJECT_ICMPX_UNREACH, Code: unix.NFT_REJECT_ICMPX_ADMIN_PROHIBITED}
}

func nativeUint32(v uint32) []byte {
	return binary.NativeEndian.AppendUint32(nil, v)
}
