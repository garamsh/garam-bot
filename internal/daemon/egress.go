package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	declaration "github.com/garamsh/garam-bot/api/declaration/v1alpha1"
	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// ConditionEgressNarrowed is the Bot condition the daemon writes for a Bot that declares
// permissions.egress and has a workspace from the daemon's provider: whether its workspace reaches
// exactly the hosts the Bot declares.
const ConditionEgressNarrowed = "EgressNarrowed"

// The reasons of ConditionEgressNarrowed.
const (
	// reasonHostsEnforced: the workspace reaches the hosts the Bot declares, which the place's rule
	// allows.
	reasonHostsEnforced = "HostsEnforced"
	// reasonNoNetwork: the place's network is off, so the workspace reaches nothing, narrower than
	// the hosts the Bot declares.
	reasonNoNetwork = "NoNetwork"
	// reasonNoAllowedHosts: no host the Bot declares is allowed — every one is outside the place's
	// rule, or resolved to nothing — so the daemon acquires no workspace rather than give it a
	// network wider than the Bot declared.
	reasonNoAllowedHosts = "NoAllowedHosts"
)

// egressTimeout bounds one host's resolution.
const egressTimeout = 5 * time.Second

// refusedRanges are the IPv4 ranges the place's network rule refuses, matching the container
// provider's own (pkg/containerworkspace): this network, RFC 1918, carrier-grade NAT, link-local
// with the cloud metadata addresses, the protocol and benchmarking assignments, multicast and the
// reserved block. The place has no IPv6 rule, so every IPv6 address is outside it too.
var refusedRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// egressEntry is one Bot's resolved egress, kept so that the condition and acquire answer from one
// resolution.
type egressEntry struct {
	hosts   []string
	rules   []workspace.EgressRule
	dropped []string
	err     error
}

// egressResolver answers a declared egress host's addresses, the place's own resolver where the
// daemon names none.
func (s *service) egressResolver() func(string) ([]netip.Addr, error) {
	if s.opts.EgressResolver != nil {
		return s.opts.EgressResolver
	}

	return defaultEgressResolver
}

// defaultEgressResolver is the place's resolver: the host's own, bounded by egressTimeout.
func defaultEgressResolver(host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(context.Background(), egressTimeout)
	defer cancel()

	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// egressLocked is the resolved egress of a Bot, from the cache or made now, keyed by the hosts the
// Bot declares so a declaration that changes resolves again. The resolution is what the daemon's
// caller does per NET-1: a host name is the caller's to resolve into interface 3's prefixes. It is
// cached because both the condition and acquire answer from it, and a resolution reaches the
// network; refreshing an address that a CDN has rotated is follow-up work. prepareEgress resolves a
// Bot's declaration off this lock, so this reaches the network under it only for a Bot that no write
// prepared. s.mu is held.
func (s *service) egressLocked(bot *declaration.Bot) egressEntry {
	hosts := egressHosts(bot.Spec.Permissions.Egress)
	if held, ok := s.egress[bot.Name]; ok && slices.Equal(held.hosts, hosts) {
		return held
	}
	entry := s.resolveEntry(bot.Spec.Permissions.Egress)
	s.egress[bot.Name] = entry

	return entry
}

// prepareEgress resolves the egress hosts a Bot body declares before the service lock is taken, so
// writeStatus reaches the network with the lock held only for a Bot no write prepared. A body that
// is no Bot, or a place whose network is off, leaves the cache as it is.
func (s *service) prepareEgress(name string, body []byte) {
	if !s.opts.WorkspaceNetwork {
		return
	}
	var bot struct {
		Spec struct {
			Permissions struct {
				Egress []declaration.EgressPermission `json:"egress"`
			} `json:"permissions"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(body, &bot); err != nil {
		return
	}
	egress := bot.Spec.Permissions.Egress
	hosts := egressHosts(egress)
	s.mu.Lock()
	held, ok := s.egress[name]
	s.mu.Unlock()
	if ok && slices.Equal(held.hosts, hosts) {
		return
	}
	entry := s.resolveEntry(egress)
	s.mu.Lock()
	s.egress[name] = entry
	s.mu.Unlock()
}

// resolveEntry resolves a declaration and records a failure where the place can read it.
func (s *service) resolveEntry(egress []declaration.EgressPermission) egressEntry {
	entry := egressEntry{hosts: egressHosts(egress)}
	entry.rules, entry.dropped, entry.err = s.resolveEgress(egress)
	if entry.err != nil {
		s.log.Warn("the daemon cannot resolve a Bot's egress", "hosts", entry.hosts, "error", entry.err)
	}

	return entry
}

// egressHosts is the declared hosts of a Bot, as the key a resolution is cached under.
func egressHosts(egress []declaration.EgressPermission) []string {
	hosts := make([]string, 0, len(egress))
	for _, e := range egress {
		hosts = append(hosts, e.Host)
	}

	return hosts
}

// resolveEgress resolves each declared host and keeps only the addresses the place's rule allows,
// answering one rule per kept address (TCP, every port) and the hosts that yielded none. A host
// whose resolution fails is dropped, so nothing is widened on a resolver that cannot answer.
func (s *service) resolveEgress(egress []declaration.EgressPermission) ([]workspace.EgressRule, []string, error) {
	host := hostAddresses()
	resolve := s.egressResolver()
	var rules []workspace.EgressRule
	var dropped []string
	var failed error
	for _, e := range egress {
		addresses, err := resolve(e.Host)
		if err != nil {
			dropped = append(dropped, e.Host)
			failed = fmt.Errorf("resolve egress host %s: %w", e.Host, err)
			continue
		}
		kept := 0
		for _, address := range addresses {
			prefix := netip.PrefixFrom(address, address.BitLen())
			if !placeAllows(address, host) || slices.ContainsFunc(rules, func(r workspace.EgressRule) bool { return r.Prefix == prefix }) {
				continue
			}
			rules = append(rules, workspace.EgressRule{Prefix: prefix, Protocol: workspace.ProtocolTCP})
			kept++
		}
		if kept == 0 {
			dropped = append(dropped, e.Host)
		}
	}

	return rules, dropped, failed
}

// placeAllows reports whether the place's rule lets a workspace reach addr: a public IPv4 address
// that is none of the host's own. IPv6 is outside the rule whole.
func placeAllows(addr netip.Addr, host []netip.Addr) bool {
	if !addr.Is4() || addr.IsLoopback() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() || addr.IsUnspecified() || slices.Contains(host, addr) {
		return false
	}

	return !slices.ContainsFunc(refusedRanges, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// hostAddresses are the host's own non-loopback IPv4 addresses, which the place's rule refuses.
func hostAddresses() []netip.Addr {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var host []netip.Addr
	for _, address := range addresses {
		ipnet, ok := address.(*net.IPNet)
		if !ok {
			continue
		}
		v4 := ipnet.IP.To4()
		if v4 == nil || v4.IsLoopback() {
			continue
		}
		if addr, ok := netip.AddrFromSlice(v4); ok {
			host = append(host, addr)
		}
	}

	return host
}

// egressConditionLocked is the Bot's EgressNarrowed condition, and whether the daemon writes one:
// only a Bot that declares permissions.egress and has a workspace from the daemon's provider has an
// egress to report. s.mu is held.
func (s *service) egressConditionLocked(bot *declaration.Bot) (metav1.Condition, bool) {
	if len(bot.Spec.Permissions.Egress) == 0 || !s.hasWorkspaceLocked(bot) {
		return metav1.Condition{}, false
	}
	condition := metav1.Condition{Type: ConditionEgressNarrowed, ObservedGeneration: bot.Generation}
	if !s.opts.WorkspaceNetwork {
		condition.Status, condition.Reason = metav1.ConditionFalse, reasonNoNetwork
		condition.Message = "the place's network is off, so the workspace reaches nothing"

		return condition, true
	}
	entry := s.egressLocked(bot)
	if len(entry.rules) == 0 {
		condition.Status, condition.Reason = metav1.ConditionFalse, reasonNoAllowedHosts
		condition.Message = "no declared host is allowed: " + strings.Join(entry.dropped, ", ")

		return condition, true
	}
	condition.Status, condition.Reason = metav1.ConditionTrue, reasonHostsEnforced
	if len(entry.dropped) == 0 {
		condition.Message = "every declared host is allowed"
	} else {
		condition.Message = "outside the place's rule, so not allowed: " + strings.Join(entry.dropped, ", ")
	}

	return condition, true
}

// EgressRules resolves the egress hosts the Bot name declares to interface 3 rules, keeping only the
// addresses the place's rule allows (NET-1). It is what acquire writes into the workspace's spec.
func (s *service) EgressRules(name string) ([]workspace.EgressRule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.objects[v1alpha1.KindBot+"/"+name]
	if !ok {
		return nil, fmt.Errorf("%w: no Bot %s", ErrNotFound, name)
	}
	bot, ok := o.value.(*declaration.Bot)
	if !ok {
		return nil, fmt.Errorf("%w: no Bot %s", ErrNotFound, name)
	}
	entry := s.egressLocked(bot)

	return entry.rules, entry.err
}
