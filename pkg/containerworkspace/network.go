package containerworkspace

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
)

// holderBinary is the file helper's path in its own image.
const holderBinary = "/workspacefile"

// refusedRanges are the IPv4 ranges a networked workspace does not reach: this network, RFC 1918,
// carrier-grade NAT (RFC 6598), link-local with the cloud metadata addresses, the protocol and
// benchmarking assignments, multicast and the reserved block with broadcast. IPv6 is refused whole.
var refusedRanges = []string{
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.168.0.0/16",
	"198.18.0.0/15",
	"224.0.0.0/4",
	"240.0.0.0/4",
}

// resolvers answer a networked workspace's DNS. The engine would otherwise hand it the host's
// resolver, which is often a private address, and so refused.
var resolvers = []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("8.8.8.8")}

// refused is what a holder's filter is given: the ranges, and each IPv4 address of this host, which
// a public address of its own is in none of them. The daemon and its engine are on one host.
func refused(host []net.Addr) []string {
	prefixes := append([]string(nil), refusedRanges...)
	for _, address := range host {
		ipnet, ok := address.(*net.IPNet)
		if !ok {
			continue
		}
		if v4 := ipnet.IP.To4(); v4 != nil && !v4.IsLoopback() {
			prefixes = append(prefixes, v4.String()+"/32")
		}
	}

	return prefixes
}

func refusedHere() ([]string, error) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("list the host's addresses: %w", err)
	}

	return refused(addresses), nil
}

// checkEgress refuses a rule the place's public rule does not allow. The provider narrows a
// workspace to the rules its caller writes and never widens them, so a rule it cannot honour is
// refused rather than dropped or run wider (NET-1). The daemon computes the intersection the place
// allows and writes only that, so this is a backstop against another caller.
func (p *Provider) checkEgress(egress []v1alpha1.EgressRule) error {
	refused, err := refusedHere()
	if err != nil {
		return err
	}
	ranges := make([]netip.Prefix, 0, len(refused))
	for _, prefix := range refused {
		parsed, err := netip.ParsePrefix(prefix)
		if err != nil {
			return err
		}
		ranges = append(ranges, parsed)
	}
	for _, rule := range egress {
		if !rule.Prefix.Addr().Is4() || slices.ContainsFunc(ranges, rule.Prefix.Overlaps) {
			return fmt.Errorf("%w: egress to %s is outside the place's rule", v1alpha1.ErrInvalid, rule.Prefix)
		}
	}

	return nil
}

// networked reports whether a workspace's container joins a holder's network namespace.
func networked(c container.InspectResponse) bool {
	return c.HostConfig != nil && c.HostConfig.NetworkMode.IsContainer()
}

// ensureNetwork makes the place's bridge network unless the engine holds it. It is kept when its
// last workspace is deleted.
func (p *Provider) ensureNetwork(ctx context.Context) error {
	name := p.networkName()
	res, err := p.engine.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	if err == nil {
		if res.Network.Labels[labelPlace] != p.cfg.Place {
			return fmt.Errorf("%w: network %s was made by another creator", v1alpha1.ErrConflict, name)
		}

		return nil
	}
	if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("inspect network %s: %w", name, err)
	}
	ipv6 := false
	if _, err := p.engine.NetworkCreate(ctx, name, client.NetworkCreateOptions{Driver: "bridge", EnableIPv6: &ipv6, Labels: map[string]string{labelPlace: p.cfg.Place}}); err != nil {
		return fmt.Errorf("create network %s: %w", name, err)
	}

	return nil
}

// holderFor is the container that holds a networked workspace's network namespace: the helper image
// on the place's network, with the one capability its filter needs, which the workspace has not. It
// has no restart policy: after the host restarts, a workspace cannot join it until Start has made its
// filter again.
func (p *Provider) holderFor(args []string) (*container.Config, *container.HostConfig) {
	config := &container.Config{
		Image:  p.cfg.HelperImage,
		User:   "0:0",
		Cmd:    append([]string{"guard"}, args...),
		Labels: map[string]string{labelPlace: p.cfg.Place},
	}
	host := &container.HostConfig{
		NetworkMode:    container.NetworkMode(p.networkName()),
		CapDrop:        []string{"ALL"},
		CapAdd:         []string{"NET_ADMIN"},
		SecurityOpt:    []string{"no-new-privileges"},
		ReadonlyRootfs: true,
		DNS:            resolvers,
	}

	return config, host
}

// filterArgs is the policy a holder's guard installs and the block probe repeats. With no egress
// rule, the place's rule refuses the private, link-local, host and IPv6 ranges. With rules, the
// workspace is permitted each rule's prefix over its protocol and ports — every port where the rule
// names none — and a DNS query to the resolvers on port 53 alone, and refused everything else
// (NET-1).
func (p *Provider) filterArgs(egress []v1alpha1.EgressRule) ([]string, error) {
	if len(egress) == 0 {
		prefixes, err := refusedHere()
		if err != nil {
			return nil, err
		}

		return append([]string{"refuse"}, prefixes...), nil
	}
	names := make([]string, 0, len(resolvers))
	for _, resolver := range resolvers {
		names = append(names, resolver.String())
	}
	args := []string{"permit", strings.Join(names, ",")}
	for _, rule := range egress {
		args = append(args, permitArg(rule))
	}

	return args, nil
}

// permitArg is one egress rule as the helper's permit policy takes it:
// <prefix>/<protocol>[/<ports>], the ports comma-separated, each first-last or one port.
func permitArg(rule v1alpha1.EgressRule) string {
	arg := rule.Prefix.String() + "/" + string(rule.Protocol)
	if len(rule.Ports) == 0 {
		return arg
	}
	ports := make([]string, 0, len(rule.Ports))
	for _, p := range rule.Ports {
		if p.First == p.Last {
			ports = append(ports, strconv.Itoa(int(p.First)))
			continue
		}
		ports = append(ports, fmt.Sprintf("%d-%d", p.First, p.Last))
	}

	return arg + "/" + strings.Join(ports, ",")
}

// buildNetwork makes the holder of a new workspace, filtered, and returns the network mode that
// joins it. The helper image is held already: installHelper pulled it.
func (p *Provider) buildNetwork(ctx context.Context, name v1alpha1.Name, egress []v1alpha1.EgressRule) (container.NetworkMode, error) {
	if err := p.ensureNetwork(ctx); err != nil {
		return "", err
	}
	// A holder a failed Create of this name left is not this workspace's.
	if err := p.removeHolder(ctx, name); err != nil {
		return "", err
	}
	args, err := p.filterArgs(egress)
	if err != nil {
		return "", err
	}
	config, host := p.holderFor(args)
	created, err := p.engine.ContainerCreate(ctx, client.ContainerCreateOptions{Name: p.holderName(name), Config: config, HostConfig: host})
	if err != nil {
		return "", fmt.Errorf("create container %s: %w", p.holderName(name), err)
	}
	if err := p.startHolder(ctx, name, args); err != nil {
		return "", err
	}

	return container.NetworkMode("container:" + created.ID), nil
}

// startHolder starts the holder and returns once its namespace is filtered: the guard installs its
// filter in its own time, so the block run here is what the workspace's start waits for, and it
// carries the addresses the host has now.
func (p *Provider) startHolder(ctx context.Context, name v1alpha1.Name, args []string) error {
	holder := p.holderName(name)
	if err := p.startContainer(ctx, holder); err != nil {
		return err
	}
	res, err := p.exec(ctx, holder, append([]string{holderBinary, "block"}, args...), nil)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("filter the network of %s: exit %d: %s", name, res.ExitCode, res.Stderr)
	}

	return nil
}

// restoreNetwork readies the holder of a workspace about to be started. A workspace left running
// while its holder was not holds a namespace nothing is connected to, and is stopped first.
func (p *Provider) restoreNetwork(ctx context.Context, name v1alpha1.Name, c container.InspectResponse) error {
	res, err := p.engine.ContainerInspect(ctx, p.holderName(name), client.ContainerInspectOptions{})
	if err != nil {
		return fmt.Errorf("inspect container %s: %w", p.holderName(name), err)
	}
	if (res.Container.State == nil || !res.Container.State.Running) && c.State != nil && c.State.Running {
		if _, err := p.engine.ContainerStop(ctx, c.ID, client.ContainerStopOptions{}); err != nil && !cerrdefs.IsNotModified(err) {
			return fmt.Errorf("stop container %s: %w", c.Name, err)
		}
	}
	spec, err := specOf(c)
	if err != nil {
		return err
	}
	args, err := p.filterArgs(spec.Egress)
	if err != nil {
		return err
	}

	return p.startHolder(ctx, name, args)
}

// refuseNetwork refuses a networked workspace where the place's network is off, and cuts it off:
// the engine cannot move a container to another network, so the workspace is deleted to be made
// again without one.
func (p *Provider) refuseNetwork(ctx context.Context, name v1alpha1.Name, c container.InspectResponse) error {
	if p.cfg.PublicNetwork || !networked(c) {
		return nil
	}
	if err := p.stopHolder(ctx, name); err != nil {
		return err
	}

	return fmt.Errorf("%w: %s was made with a network, which the place has turned off: delete it", v1alpha1.ErrConflict, name)
}

// CutOffNetworks stops the place's running holders where its network is off, so that a workspace
// made with one loses it while it still runs. Where the network is on it does nothing.
func (p *Provider) CutOffNetworks(ctx context.Context) error {
	if p.cfg.PublicNetwork {
		return nil
	}
	listed, err := p.engine.ContainerList(ctx, client.ContainerListOptions{Filters: make(client.Filters).Add("label", labelPlace+"="+p.cfg.Place)})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	for _, item := range listed.Items {
		holder := item.Labels[labelWorkspace] == "" && slices.ContainsFunc(item.Names, func(n string) bool { return strings.HasSuffix(n, holderSuffix) })
		if !holder {
			continue
		}
		if err := p.stopContainer(ctx, item.ID); err != nil {
			return err
		}
	}

	return nil
}

func (p *Provider) stopHolder(ctx context.Context, name v1alpha1.Name) error {
	return p.stopContainer(ctx, p.holderName(name))
}

// stopContainer stops a container, which is not an error when it is stopped or gone.
func (p *Provider) stopContainer(ctx context.Context, id string) error {
	_, err := p.engine.ContainerStop(ctx, id, client.ContainerStopOptions{})
	if err != nil && !cerrdefs.IsNotModified(err) && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("stop container %s: %w", id, err)
	}

	return nil
}

// networkMode is the network mode of a new workspace's container: none, its loopback alone, unless
// the place's network is on, and then its holder's namespace, which this makes.
func (p *Provider) networkMode(ctx context.Context, name v1alpha1.Name, egress []v1alpha1.EgressRule) (container.NetworkMode, error) {
	if !p.cfg.PublicNetwork {
		return "none", nil
	}

	return p.buildNetwork(ctx, name, egress)
}

func (p *Provider) removeHolder(ctx context.Context, name v1alpha1.Name) error {
	_, err := p.engine.ContainerRemove(ctx, p.holderName(name), client.ContainerRemoveOptions{Force: true})
	if err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("remove container %s: %w", p.holderName(name), err)
	}

	return nil
}
