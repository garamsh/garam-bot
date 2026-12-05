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
	table := &nftables.Table{Name: name, Family: nftables.TableFamilyINet}
	// Adding before deleting makes the delete succeed on a namespace that holds no such table.
	conn.AddTable(table)
	conn.DelTable(table)
	conn.AddTable(table)

	accept := nftables.ChainPolicyAccept
	output := conn.AddChain(&nftables.Chain{Name: "output", Table: table, Type: nftables.ChainTypeFilter, Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityFilter, Policy: &accept})
	rule := func(chain *nftables.Chain, exprs ...expr.Any) {
		conn.AddRule(&nftables.Rule{Table: table, Chain: chain, Exprs: exprs})
	}
	rule(output, append(onLoopback(expr.MetaKeyOIFNAME), &expr.Verdict{Kind: expr.VerdictAccept})...)
	rule(output, append(ofFamily(unix.NFPROTO_IPV6), refuse())...)
	for _, prefix := range refused {
		mask := [4]byte{}
		for i := range prefix.Bits() {
			mask[i/8] |= 0x80 >> (i % 8)
		}
		address := prefix.Masked().Addr().As4()
		rule(output, append(ofFamily(unix.NFPROTO_IPV4),
			// The destination address, at its offset in the IPv4 header.
			&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
			&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: mask[:], Xor: []byte{0, 0, 0, 0}},
			&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: address[:]},
			refuse())...)
	}

	drop := nftables.ChainPolicyDrop
	input := conn.AddChain(&nftables.Chain{Name: "input", Table: table, Type: nftables.ChainTypeFilter, Hooknum: nftables.ChainHookInput, Priority: nftables.ChainPriorityFilter, Policy: &drop})
	rule(input, append(onLoopback(expr.MetaKeyIIFNAME), &expr.Verdict{Kind: expr.VerdictAccept})...)
	rule(input,
		&expr.Ct{Register: 1, Key: expr.CtKeySTATE},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: nativeUint32(expr.CtStateBitESTABLISHED | expr.CtStateBitRELATED), Xor: nativeUint32(0)},
		&expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: nativeUint32(0)},
		&expr.Verdict{Kind: expr.VerdictAccept})

	if err := conn.Flush(); err != nil {
		return fmt.Errorf("install the filter %s: %w", name, err)
	}

	return nil
}

func onLoopback(key expr.MetaKey) []expr.Any {
	name := make([]byte, unix.IFNAMSIZ)
	copy(name, "lo")

	return []expr.Any{&expr.Meta{Key: key, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: name}}
}

func ofFamily(family byte) []expr.Any {
	return []expr.Any{&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1}, &expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{family}}}
}

// refuse answers the sender that the destination is prohibited, so a connect fails at once.
func refuse() expr.Any {
	return &expr.Reject{Type: unix.NFT_REJECT_ICMPX_UNREACH, Code: unix.NFT_REJECT_ICMPX_ADMIN_PROHIBITED}
}

func nativeUint32(v uint32) []byte {
	return binary.NativeEndian.AppendUint32(nil, v)
}
