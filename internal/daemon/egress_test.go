package daemon_test

import (
	"errors"
	"fmt"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// egressBot is a Bot of the fixture's standard class, so it has a workspace, that declares the given
// egress hosts.
func egressBot(name string, hosts ...string) []byte {
	return egressBotOf(name, true, hosts...)
}

// egressBotNoWorkspace is the same Bot with no attachment, so the daemon gives it no workspace.
func egressBotNoWorkspace(name string, hosts ...string) []byte {
	return egressBotOf(name, false, hosts...)
}

func egressBotOf(name string, workspace bool, hosts ...string) []byte {
	egress := ""
	for i, host := range hosts {
		if i > 0 {
			egress += ","
		}
		egress += fmt.Sprintf(`{"host":%q}`, host)
	}
	attachments := ""
	if workspace {
		attachments = `"workspaces":[{"name":"main","template":{"class":"standard","lifetime":"Bot"}}],`
	}
	return []byte(fmt.Sprintf(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":%q},`+
		`"spec":{"persona":{"role":"Helper"},"agent":{"harness":"claude-code"},%s"permissions":{"egress":[%s]}}}`, name, attachments, egress))
}

// startWithWorkspace starts the fixture with the container provider linked and its standard class, so
// a Bot of the class has a workspace.
func startWithWorkspace(t *testing.T, network bool) daemon.Service {
	t.Helper()
	_, svc := startWithWorkspaceAnd(t, network, resolveTestHost)

	return svc
}

// startWithWorkspaceAnd is startWithWorkspace with the resolver named, returning the fixture so a
// test can move its clock.
func startWithWorkspaceAnd(t *testing.T, network bool, resolver func(string) ([]netip.Addr, error)) (*fixture, daemon.Service) {
	t.Helper()
	f := newFixture(t)
	f.opts.WorkspaceNetwork = network
	f.opts.WorkspaceProviderName = "container"
	f.opts.WorkspaceImages = map[string]string{"claude-code": "registry.example/claude-code@sha256:0000"}
	f.opts.EgressResolver = resolver
	svc := f.start(t)
	_, _, err := svc.PutObject(v1alpha1.KindWorkspaceClass, "standard", []byte(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"WorkspaceClass",`+
		`"metadata":{"name":"standard"},"spec":{"provider":"container","resources":{"cpu":"1","memory":"1Gi","disk":"1Gi"}}}`), daemon.Precondition{})
	require.NoError(t, err)

	return f, svc
}

// egressCondition is the Bot's EgressNarrowed condition, and whether it holds one.
func egressCondition(t *testing.T, svc daemon.Service, name string) (status, reason, message string, ok bool) {
	t.Helper()
	for _, c := range objectOf(t, getBot(t, svc, name)).Status.Conditions {
		if c.Type == daemon.ConditionEgressNarrowed {
			return c.Status, c.Reason, c.Message, true
		}
	}
	return "", "", "", false
}

// A Bot that declares egress where the place's network is on reaches the hosts it names: the daemon
// writes EgressNarrowed True, naming any declared host the place's rule does not allow. A Bot that
// declares none has no such condition.
func TestService_ReportsTheEgressOfABotThatDeclaresHosts(t *testing.T) {
	svc := startWithWorkspace(t, true)
	_, _, err := svc.PutObject("Bot", "narrow", egressBot("narrow", "example.com"), daemon.Precondition{})
	require.NoError(t, err)
	putBot(t, svc, "closed", "", "Helper")

	status, reason, message, ok := egressCondition(t, svc, "narrow")
	require.True(t, ok, "a Bot that declares egress where the network is on")
	assert.Equal(t, "True", status)
	assert.Equal(t, "HostsEnforced", reason)
	assert.Contains(t, message, "every declared host is allowed")

	_, _, _, ok = egressCondition(t, svc, "closed")
	assert.False(t, ok, "a Bot that declares none has no network to be narrower than its egress")

	// A declaration that drops its egress loses the condition.
	_, _, err = svc.PutObject("Bot", "narrow", egressBot("narrow"), daemon.Precondition{})
	require.NoError(t, err)
	_, _, _, ok = egressCondition(t, svc, "narrow")
	assert.False(t, ok)
}

// A host outside the place's rule is dropped: named in the condition where another host remains, and
// leaving no allowed host where it is the only one.
func TestService_DropsAHostOutsideThePlacesRule(t *testing.T) {
	svc := startWithWorkspace(t, true)
	_, _, err := svc.PutObject("Bot", "mixed", egressBot("mixed", "example.com", "private.example"), daemon.Precondition{})
	require.NoError(t, err)

	status, reason, message, ok := egressCondition(t, svc, "mixed")
	require.True(t, ok)
	assert.Equal(t, "True", status)
	assert.Equal(t, "HostsEnforced", reason)
	assert.Contains(t, message, "private.example", "the dropped host is named")

	_, _, err = svc.PutObject("Bot", "none", egressBot("none", "private.example"), daemon.Precondition{})
	require.NoError(t, err)
	status, reason, _, ok = egressCondition(t, svc, "none")
	require.True(t, ok)
	assert.Equal(t, "False", status)
	assert.Equal(t, "NoAllowedHosts", reason)
}

// A Bot that declares egress where the place's network is off reaches nothing, and its condition
// says why.
func TestService_ReportsTheNetworkIsOffForABotThatDeclaresEgress(t *testing.T) {
	svc := startWithWorkspace(t, false)
	_, _, err := svc.PutObject("Bot", "wide", egressBot("wide", "example.com"), daemon.Precondition{})
	require.NoError(t, err)

	status, reason, message, ok := egressCondition(t, svc, "wide")
	require.True(t, ok)
	assert.Equal(t, "False", status)
	assert.Equal(t, "NoNetwork", reason)
	assert.Contains(t, message, "network is off")
}

func TestService_WritesNoEgressConditionForABotWithNoWorkspace(t *testing.T) {
	svc := startWithWorkspace(t, true)
	_, _, err := svc.PutObject("Bot", "noworkspace", egressBotNoWorkspace("noworkspace", "example.com"), daemon.Precondition{})
	require.NoError(t, err)
	_, _, _, ok := egressCondition(t, svc, "noworkspace")
	assert.False(t, ok, "a Bot the daemon gives no workspace has no network to be narrower than its egress")
}

// A host that does not resolve is retried: the condition says ResolutionFailed while it fails, and
// HostsEnforced once the resolver answers and the backoff has passed.
func TestService_RetriesAHostThatDoesNotResolve(t *testing.T) {
	var resolves atomic.Bool
	resolver := func(host string) ([]netip.Addr, error) {
		if host != "flaky.example" {
			return resolveTestHost(host)
		}
		if !resolves.Load() {
			return nil, errors.New("no such host")
		}

		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	f, svc := startWithWorkspaceAnd(t, true, resolver)
	_, _, err := svc.PutObject("Bot", "flaky", egressBot("flaky", "flaky.example"), daemon.Precondition{})
	require.NoError(t, err)

	status, reason, message, ok := egressCondition(t, svc, "flaky")
	require.True(t, ok)
	assert.Equal(t, "False", status)
	assert.Equal(t, "ResolutionFailed", reason)
	assert.Contains(t, message, "flaky.example")

	// The resolver answers; past the backoff the next write resolves and enforces the host.
	resolves.Store(true)
	f.clock.Add(10 * time.Minute)
	_, _, err = svc.PutObject("Bot", "flaky", egressBot("flaky", "flaky.example"), daemon.Precondition{})
	require.NoError(t, err)

	status, reason, message, ok = egressCondition(t, svc, "flaky")
	require.True(t, ok)
	assert.Equal(t, "True", status)
	assert.Equal(t, "HostsEnforced", reason)
	assert.Contains(t, message, "every declared host is allowed")
}
