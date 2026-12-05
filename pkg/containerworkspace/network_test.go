package containerworkspace

import (
	"net"
	"net/netip"
	"slices"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRefused_CoversEveryAddressAWorkspaceMayNotReachAndNoPublicOne(t *testing.T) {
	_, own, err := net.ParseCIDR("203.0.113.7/24")
	require.NoError(t, err)
	own.IP = net.ParseIP("203.0.113.7")
	loopback := &net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)}
	sixth := &net.IPNet{IP: net.ParseIP("2001:db8::1"), Mask: net.CIDRMask(64, 128)}
	var prefixes []netip.Prefix
	for _, s := range refused([]net.Addr{own, loopback, sixth}) {
		prefixes = append(prefixes, netip.MustParsePrefix(s))
	}
	covered := func(address string) bool {
		return slices.ContainsFunc(prefixes, func(p netip.Prefix) bool { return p.Contains(netip.MustParseAddr(address)) })
	}

	for _, address := range []string{
		"10.1.2.3", "172.16.0.1", "172.31.255.255", "192.168.1.1", "100.64.0.1", "100.127.255.255",
		"169.254.169.254", "0.0.0.0", "224.0.0.1", "255.255.255.255", "203.0.113.7",
	} {
		assert.True(t, covered(address), "%s is refused", address)
	}
	for _, address := range []string{"1.1.1.1", "8.8.8.8", "172.32.0.1", "100.128.0.1", "203.0.113.8", "127.0.0.1"} {
		assert.False(t, covered(address), "%s is not refused", address)
	}
}

func TestHolderFor_HoldsOneCapabilityOnThePlacesNetworkAndNeverRestartsItself(t *testing.T) {
	p := provider(t)

	config, host := p.holderFor([]string{"10.0.0.0/8"})

	assert.Equal(t, helperImage, config.Image)
	assert.Equal(t, []string{"guard", "10.0.0.0/8"}, []string(config.Cmd))
	assert.Equal(t, "test", config.Labels[labelPlace])
	assert.Empty(t, config.Labels[labelWorkspace], "a holder is listed as no workspace")
	assert.Equal(t, container.NetworkMode("garam-test.net"), host.NetworkMode)
	assert.Equal(t, []string{"ALL"}, host.CapDrop)
	assert.Equal(t, []string{"NET_ADMIN"}, host.CapAdd)
	assert.Equal(t, []string{"no-new-privileges"}, host.SecurityOpt)
	assert.True(t, host.ReadonlyRootfs)
	assert.Empty(t, host.RestartPolicy.Name)
	assert.Equal(t, resolvers, host.DNS)
}

func TestRefuseNetwork_PassesWhereTheNetworkIsOnOrTheWorkspaceHasNone(t *testing.T) {
	joined := container.InspectResponse{HostConfig: &container.HostConfig{NetworkMode: "container:abc"}}
	none := container.InspectResponse{HostConfig: &container.HostConfig{NetworkMode: "none"}}
	on := provider(t)
	on.cfg.PublicNetwork = true
	off := provider(t)

	assert.NoError(t, on.refuseNetwork(t.Context(), "ws", joined))
	assert.NoError(t, off.refuseNetwork(t.Context(), "ws", none))
	// Off and joined, the holder is stopped before anything else, which this engine cannot answer.
	assert.ErrorContains(t, off.refuseNetwork(t.Context(), "ws", joined), "stop container garam-test-ws.net")
}
