package daemon_test

import (
	"fmt"
	"testing"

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
	f := newFixture(t)
	f.opts.WorkspaceNetwork = network
	f.opts.WorkspaceProviderName = "container"
	f.opts.WorkspaceImages = map[string]string{"claude-code": "registry.example/claude-code@sha256:0000"}
	svc := f.start(t)
	_, _, err := svc.PutObject(v1alpha1.KindWorkspaceClass, "standard", []byte(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"WorkspaceClass",`+
		`"metadata":{"name":"standard"},"spec":{"provider":"container","resources":{"cpu":"1","memory":"1Gi","disk":"1Gi"}}}`), daemon.Precondition{})
	require.NoError(t, err)
	return svc
}

// egressCondition is the Bot's EgressNarrowed condition, and whether it holds one.
func egressCondition(t *testing.T, svc daemon.Service, name string) (reason string, ok bool) {
	t.Helper()
	for _, c := range objectOf(t, getBot(t, svc, name)).Status.Conditions {
		if c.Type == daemon.ConditionEgressNarrowed {
			assert.Equal(t, "False", c.Status)
			return c.Reason, true
		}
	}
	return "", false
}

func TestService_SaysAWorkspaceIsWiderThanTheEgressABotDeclared(t *testing.T) {
	svc := startWithWorkspace(t, true)
	_, _, err := svc.PutObject("Bot", "wide", egressBot("wide", "example.com"), daemon.Precondition{})
	require.NoError(t, err)
	putBot(t, svc, "closed", "", "Helper")

	reason, ok := egressCondition(t, svc, "wide")
	assert.True(t, ok, "a Bot that declares egress where the network is on")
	assert.Equal(t, "HostsNotEnforced", reason)
	_, ok = egressCondition(t, svc, "closed")
	assert.False(t, ok, "a Bot that declares none has no network, so nothing wider than it declared")

	// A declaration that drops its egress loses the condition.
	_, _, err = svc.PutObject("Bot", "wide", egressBot("wide"), daemon.Precondition{})
	require.NoError(t, err)
	_, ok = egressCondition(t, svc, "wide")
	assert.False(t, ok)
}

func TestService_WritesNoEgressConditionWhereTheNetworkIsOff(t *testing.T) {
	svc := startWithWorkspace(t, false)
	_, _, err := svc.PutObject("Bot", "wide", egressBot("wide", "example.com"), daemon.Precondition{})
	require.NoError(t, err)
	_, ok := egressCondition(t, svc, "wide")
	assert.False(t, ok, "its workspace has no network, narrower than declared")
}

func TestService_WritesNoEgressConditionForABotWithNoWorkspace(t *testing.T) {
	svc := startWithWorkspace(t, true)
	_, _, err := svc.PutObject("Bot", "noworkspace", egressBotNoWorkspace("noworkspace", "example.com"), daemon.Precondition{})
	require.NoError(t, err)
	_, ok := egressCondition(t, svc, "noworkspace")
	assert.False(t, ok, "a Bot the daemon gives no workspace has no network to be wider than its egress")
}
