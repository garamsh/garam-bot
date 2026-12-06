package daemon_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/internal/daemon"
)

func egressBot(name string, hosts ...string) []byte {
	egress := ""
	for i, host := range hosts {
		if i > 0 {
			egress += ","
		}
		egress += fmt.Sprintf(`{"host":%q}`, host)
	}
	return []byte(fmt.Sprintf(`{"apiVersion":"bot.garam.sh/v1alpha1","kind":"Bot","metadata":{"name":%q},`+
		`"spec":{"persona":{"role":"Helper"},"agent":{"harness":"claude-code"},"permissions":{"egress":[%s]}}}`, name, egress))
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
	f := newFixture(t)
	f.opts.WorkspaceNetwork = true
	svc := f.start(t)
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
	svc := newFixture(t).start(t)
	_, _, err := svc.PutObject("Bot", "wide", egressBot("wide", "example.com"), daemon.Precondition{})
	require.NoError(t, err)
	_, ok := egressCondition(t, svc, "wide")
	assert.False(t, ok, "its workspace has no network, narrower than declared")
}
