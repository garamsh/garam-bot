package containerworkspace

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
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

// A workspace with egress rules is permitted each rule's prefix over its protocol and ports, and a
// DNS query to the place's resolvers on port 53; one with none keeps the place's own rule.
func TestFilterArgs_NarrowsToTheSpecsRulesWhereItDeclaresThem(t *testing.T) {
	p := provider(t)

	permit, err := p.filterArgs([]v1alpha1.EgressRule{{Prefix: netip.MustParsePrefix("93.184.216.0/24"), Protocol: v1alpha1.ProtocolTCP}})
	require.NoError(t, err)
	assert.Equal(t, []string{"permit", "1.1.1.1,8.8.8.8", "93.184.216.0/24/tcp"}, permit, "every port where the rule names none")

	withPorts, err := p.filterArgs([]v1alpha1.EgressRule{{Prefix: netip.MustParsePrefix("93.184.216.0/24"), Protocol: v1alpha1.ProtocolUDP, Ports: []v1alpha1.PortRange{{First: 443, Last: 443}, {First: 8000, Last: 8080}}}})
	require.NoError(t, err)
	assert.Equal(t, []string{"permit", "1.1.1.1,8.8.8.8", "93.184.216.0/24/udp/443,8000-8080"}, withPorts)

	refuse, err := p.filterArgs(nil)
	require.NoError(t, err)
	assert.Equal(t, "refuse", refuse[0], "no rule keeps the place's own rule")
	assert.Contains(t, refuse, "10.0.0.0/8")
}

func TestNetworkMode_IsNoneWhileThePlacesNetworkIsOff(t *testing.T) {
	p := provider(t)

	mode, err := p.networkMode(t.Context(), "ws", nil)
	require.NoError(t, err, "off, no engine is asked for anything")
	assert.Equal(t, container.NetworkMode("none"), mode)

	// The control: on, a network is made, which this engine cannot answer.
	p.cfg.PublicNetwork = true
	_, err = p.networkMode(t.Context(), "ws", nil)
	assert.Error(t, err)
}

func TestCutOffNetworks_StopsThePlacesRunningHoldersOnlyWhileItsNetworkIsOff(t *testing.T) {
	var stopped []string
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.52")
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/json"):
			assert.Contains(t, r.URL.Query().Get("filters"), labelPlace+"=test")
			_, _ = io.WriteString(w, `[
				{"Id":"holder","Names":["/garam-test-ws.net"],"Labels":{"`+labelPlace+`":"test"}},
				{"Id":"workspace","Names":["/garam-test-ws"],"Labels":{"`+labelPlace+`":"test","`+labelWorkspace+`":"ws"}},
				{"Id":"installer","Names":["/quirky_hopper"],"Labels":{"`+labelPlace+`":"test"}}]`)
		case strings.HasSuffix(r.URL.Path, "/stop"):
			stopped = append(stopped, path.Base(path.Dir(r.URL.Path)))
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(engine.Close)
	p, err := New(Config{Host: "tcp://" + engine.Listener.Addr().String(), Place: "test", HelperImage: helperImage})
	require.NoError(t, err)
	t.Cleanup(func() { _ = p.Close() })

	p.cfg.PublicNetwork = true
	require.NoError(t, p.CutOffNetworks(t.Context()))
	assert.Empty(t, stopped, "on, every holder stays")

	p.cfg.PublicNetwork = false
	require.NoError(t, p.CutOffNetworks(t.Context()))
	assert.Equal(t, []string{"holder"}, stopped)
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
