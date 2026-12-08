package main

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"testing"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// filterChild marks the process that runs in a user and network namespace of its own.
const filterChild = "WORKSPACEFILE_FILTER_CHILD"

// filterNoCapability is the exit status the child reports when the kernel refuses the filter:
// the namespace was created, but the host withholds CAP_NET_ADMIN inside it. The parent skips
// on that, unless GARAM_BOT_REQUIRE_USERNS says the run must reach the boundary, when it fails.
const filterNoCapability = 3

// TestInstallFilter_TheTableReadBackRefusesIPv6AndEveryPrefix installs the filter in a network
// namespace of this test's own and reads the kernel's rules back. It needs a host that permits
// unprivileged user namespaces and CAP_NET_ADMIN inside one; it skips where a host offers less,
// unless the run set GARAM_BOT_REQUIRE_USERNS, as CI does, when the refusal fails the run.
func TestInstallFilter_TheTableReadBackRefusesIPv6AndEveryPrefix(t *testing.T) {
	if os.Getenv(filterChild) != "" {
		readBackFilter(t)
		return
	}
	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	child.Env = append(os.Environ(), filterChild+"=1")
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	child.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	if err := child.Start(); err != nil {
		if os.Getenv("GARAM_BOT_REQUIRE_USERNS") != "" {
			t.Fatalf("GARAM_BOT_REQUIRE_USERNS is set but this host refuses the namespace: %v", err)
		}
		t.Skipf("this host refuses an unprivileged user and network namespace: %v", err)
	}
	err := child.Wait()
	var exited *exec.ExitError
	if errors.As(err, &exited) && exited.ExitCode() == filterNoCapability {
		reason := "this host withholds CAP_NET_ADMIN inside an unprivileged user and network namespace, so the kernel refuses the nftables filter: Ubuntu 24.04's AppArmor unprivileged_userns profile does"
		if os.Getenv("GARAM_BOT_REQUIRE_USERNS") != "" {
			t.Fatalf("GARAM_BOT_REQUIRE_USERNS is set but %s", reason)
		}
		t.Skip(reason)
	}
	require.NoError(t, err, "the child's own output says which rule is missing")
}

func readBackFilter(t *testing.T) {
	prefixes := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("169.254.0.0/16"), netip.MustParsePrefix("203.0.113.7/32")}
	if err := installFilter(blockTable, prefixes); err != nil {
		if errors.Is(err, unix.EPERM) {
			os.Exit(filterNoCapability)
		}
		require.NoError(t, err)
	}

	conn, err := nftables.New()
	require.NoError(t, err)
	table := &nftables.Table{Name: blockTable, Family: nftables.TableFamilyINet}
	rules, err := conn.GetRules(table, &nftables.Chain{Name: "output", Table: table})
	require.NoError(t, err)

	var refusedFamilies []byte
	var refused []netip.Prefix
	for _, rule := range rules {
		if _, ok := rule.Exprs[len(rule.Exprs)-1].(*expr.Reject); !ok {
			continue
		}
		var compared [][]byte
		var mask []byte
		for _, e := range rule.Exprs {
			switch e := e.(type) {
			case *expr.Cmp:
				require.Equal(t, expr.CmpOpEq, e.Op)
				compared = append(compared, e.Data)
			case *expr.Bitwise:
				mask = e.Mask
			}
		}
		require.NotEmpty(t, compared)
		// A rule that compares the family alone refuses all of it.
		if len(compared) == 1 {
			refusedFamilies = append(refusedFamilies, compared[0]...)
			continue
		}
		require.Equal(t, []byte{unix.NFPROTO_IPV4}, compared[0])
		bits := 0
		for _, b := range mask {
			for ; b != 0; b <<= 1 {
				bits++
			}
		}
		refused = append(refused, netip.PrefixFrom(netip.AddrFrom4([4]byte(compared[1])), bits))
	}
	assert.Equal(t, []byte{unix.NFPROTO_IPV6}, refusedFamilies, "IPv6 is refused whole")
	assert.True(t, slices.Equal(prefixes, refused), "each prefix is refused: %v", refused)

	chains, err := conn.ListChainsOfTableFamily(nftables.TableFamilyINet)
	require.NoError(t, err)
	for _, chain := range chains {
		if chain.Name == "input" {
			require.NotNil(t, chain.Policy)
			assert.Equal(t, nftables.ChainPolicyDrop, *chain.Policy)
		}
	}
	assert.Len(t, chains, 2)

	readBackAllow(t)
}

// readBackAllow installs the allow filter and reads the kernel's rules back: each rule's prefix over
// its protocol and ports is accepted, a DNS query to the resolver on port 53 is accepted whatever
// its protocol, and one rule refuses everything else.
func readBackAllow(t *testing.T) {
	everyPort := netip.MustParsePrefix("93.184.216.0/24")
	onPorts := netip.MustParsePrefix("198.51.100.0/24")
	resolver := netip.MustParseAddr("1.1.1.1")
	require.NoError(t, installAllowFilter(blockTable, []permitRule{
		{prefix: everyPort, proto: "tcp"},
		{prefix: onPorts, proto: "udp", ports: []portRange{{first: 443, last: 443}, {first: 8000, last: 8080}}},
	}, []netip.Addr{resolver}))

	conn, err := nftables.New()
	require.NoError(t, err)
	table := &nftables.Table{Name: blockTable, Family: nftables.TableFamilyINet}
	rules, err := conn.GetRules(table, &nftables.Chain{Name: "output", Table: table})
	require.NoError(t, err)

	type matched struct {
		address netip.Prefix
		proto   *uint8
		ports   []portRange
	}
	var accepted []matched
	var rejected int
	for _, rule := range rules {
		last := rule.Exprs[len(rule.Exprs)-1]
		if _, ok := last.(*expr.Reject); ok {
			rejected++
			assert.False(t, slices.ContainsFunc(rule.Exprs, func(e expr.Any) bool { _, ok := e.(*expr.Cmp); return ok }), "the last rule refuses whatever is left, with no match")
			continue
		}
		if v, ok := last.(*expr.Verdict); !ok || v.Kind != expr.VerdictAccept {
			continue
		}
		m := matched{}
		for i, e := range rule.Exprs {
			switch e := e.(type) {
			case *expr.Meta:
				if e.Key != expr.MetaKeyL4PROTO || i+1 >= len(rule.Exprs) {
					continue
				}
				if cmp, ok := rule.Exprs[i+1].(*expr.Cmp); ok && len(cmp.Data) == 1 {
					proto := cmp.Data[0]
					m.proto = &proto
				}
			case *expr.Bitwise:
				if i+1 >= len(rule.Exprs) {
					continue
				}
				cmp, ok := rule.Exprs[i+1].(*expr.Cmp)
				require.True(t, ok)
				bits := 0
				for _, b := range e.Mask {
					for ; b != 0; b <<= 1 {
						bits++
					}
				}
				m.address = netip.PrefixFrom(netip.AddrFrom4([4]byte(cmp.Data)), bits)
			case *expr.Payload:
				if e.Base != expr.PayloadBaseTransportHeader {
					continue
				}
				for j := i + 1; j < len(rule.Exprs); j++ {
					cmp, ok := rule.Exprs[j].(*expr.Cmp)
					if !ok {
						break
					}
					switch cmp.Op {
					case expr.CmpOpEq:
						port := binary.BigEndian.Uint16(cmp.Data)
						m.ports = append(m.ports, portRange{first: port, last: port})
					case expr.CmpOpGte:
						m.ports = append(m.ports, portRange{first: binary.BigEndian.Uint16(cmp.Data)})
					case expr.CmpOpLte:
						require.NotEmpty(t, m.ports)
						m.ports[len(m.ports)-1].last = binary.BigEndian.Uint16(cmp.Data)
					}
				}
			}
		}
		accepted = append(accepted, m)
	}
	assert.Equal(t, 1, rejected, "one rule refuses whatever no rule accepts")
	assert.Contains(t, accepted, matched{address: netip.PrefixFrom(resolver, resolver.BitLen()), ports: []portRange{{first: 53, last: 53}}}, "a DNS query to the resolver on port 53 is accepted, whatever its protocol")
	assert.Contains(t, accepted, matched{address: everyPort, proto: ptr(uint8(unix.IPPROTO_TCP))}, "the rule over every port is accepted on its protocol alone")
	assert.Contains(t, accepted, matched{address: onPorts, proto: ptr(uint8(unix.IPPROTO_UDP)), ports: []portRange{{first: 443, last: 443}}}, "a rule's single port")
	assert.Contains(t, accepted, matched{address: onPorts, proto: ptr(uint8(unix.IPPROTO_UDP)), ports: []portRange{{first: 8000, last: 8080}}}, "a rule's port range")
}

func ptr[T any](v T) *T { return &v }
