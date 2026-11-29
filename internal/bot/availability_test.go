package bot_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agent "github.com/garamsh/garam-bot/api/agent/v1alpha1"
	"github.com/garamsh/garam-bot/api/agent/v1alpha1/agentfake"
	"github.com/garamsh/garam-bot/api/workspace-access/v1alpha1/reference"
	"github.com/garamsh/garam-bot/internal/bot"
)

// withSession is a running status of a bot with a workspace whose session is session.
func withSession(workspace bot.WorkspaceStatus, session bot.SessionStatus) bot.Status {
	return bot.Status{State: bot.StateRunning, Workspace: &workspace, Session: &session}
}

func TestAvailabilityOf_NamesEachReasonFromTheStateTheBotIsDrivenInto(t *testing.T) {
	const wait = 5 * time.Second
	notReady := func() *adapterPlace {
		p := startAdapter(t)
		p.ready.Store(false)
		return p
	}
	tests := []struct {
		name   string
		reason bot.AvailabilityReason
		status func(t *testing.T) bot.Status
		source bool
	}{{
		name: "a session open with a message source", reason: bot.AvailabilityAvailable, source: true,
		status: func(t *testing.T) bot.Status {
			driver := runDriver(t, startAdapter(t), driverBot(agentfake.Harness), t.TempDir(), &sleeps{}, &logs{})
			require.Eventually(t, func() bool { return driver.Status().State == agent.SessionIdle }, wait, time.Millisecond)
			return withSession(bot.WorkspaceStatus{}, driver.Status())
		},
	}, {
		name: "a process that names no reason yet", reason: bot.AvailabilityStarting, source: true,
		status: func(t *testing.T) bot.Status {
			driver, err := bot.NewDriver(bot.DriverConfig{Bot: driverBot(agentfake.Harness), Place: startAdapter(t)})
			require.NoError(t, err)
			return withSession(bot.WorkspaceStatus{}, driver.Status())
		},
	}, {
		name: "a workspace whose tokens are not written", reason: bot.AvailabilityWaitingForWorkspace, source: true,
		status: func(t *testing.T) bot.Status {
			driver := runDriver(t, notReady(), driverBot(agentfake.Harness), t.TempDir(), &sleeps{}, &logs{})
			require.Eventually(t, func() bool { return driver.Status().Reason == bot.ReasonWaitingForWorkspace }, wait, time.Millisecond)
			return withSession(bot.WorkspaceStatus{}, driver.Status())
		},
	}, {
		name: "a place whose gateway issues no tokens", reason: bot.AvailabilityWaitingForGateway, source: true,
		status: func(t *testing.T) bot.Status {
			place := startPlace(t)
			_, _, credential := place.bot()
			place.fixture(nil, "issuer", "--off")
			w, _ := drive(t, place, credential, &sleeps{})
			require.Eventually(t, func() bool { return w.Status().WaitingForGateway }, 10*time.Second, 5*time.Millisecond)
			driver := runDriver(t, notReady(), driverBot(agentfake.Harness), t.TempDir(), &sleeps{}, &logs{})
			require.Eventually(t, func() bool { return driver.Status().Reason == bot.ReasonWaitingForWorkspace }, wait, time.Millisecond)
			return withSession(w.Status(), driver.Status())
		},
	}, {
		name: "an adapter of another harness", reason: bot.AvailabilityHarnessMismatch, source: true,
		status: func(t *testing.T) bot.Status {
			driver := runDriver(t, startAdapter(t), driverBot("claude-code"), t.TempDir(), &sleeps{}, &logs{})
			require.Eventually(t, func() bool { return driver.Status().Reason == bot.ReasonHarnessMismatch }, wait, time.Millisecond)
			return withSession(bot.WorkspaceStatus{}, driver.Status())
		},
	}, {
		name: "an adapter that refuses", reason: bot.AvailabilityAdapterUnavailable, source: true,
		status: func(t *testing.T) bot.Status {
			p := startAdapter(t)
			p.refuseInfo.Store(true)
			driver := runDriver(t, p, driverBot(agentfake.Harness), t.TempDir(), &sleeps{}, &logs{})
			require.Eventually(t, func() bool { return driver.Status().Reason == bot.ReasonAdapterUnavailable }, wait, time.Millisecond)
			return withSession(bot.WorkspaceStatus{}, driver.Status())
		},
	}, {
		name: "a message source that fails", reason: bot.AvailabilityMessageSourceUnavailable, source: true,
		status: func(t *testing.T) bot.Status {
			source := &script{steps: []step{{err: errors.New("the mailbox is unreachable")}}}
			driver := runDriverOn(t, startAdapter(t), driverBot(agentfake.Harness), source, &sleeps{}, &logs{})
			require.Eventually(t, func() bool { return driver.Status().Reason == bot.ReasonSourceUnavailable }, wait, time.Millisecond)
			return withSession(bot.WorkspaceStatus{}, driver.Status())
		},
	}, {
		name: "a bot with no workspace", reason: bot.AvailabilityNoWorkspace, source: true,
		status: func(*testing.T) bot.Status { return bot.Status{State: bot.StateRunning} },
	}, {
		name: "a workspace with no message source", reason: bot.AvailabilityNoMessageSource,
		status: func(t *testing.T) bot.Status {
			driver := runDriver(t, startAdapter(t), driverBot(agentfake.Harness), t.TempDir(), &sleeps{}, &logs{})
			require.Eventually(t, func() bool { return driver.Status().State == agent.SessionIdle }, wait, time.Millisecond)
			return withSession(bot.WorkspaceStatus{}, driver.Status())
		},
	}, {
		name: "a process that stopped", reason: bot.AvailabilityStopped, source: true,
		status: func(t *testing.T) bot.Status {
			status := withSession(bot.WorkspaceStatus{}, bot.SessionStatus{State: agent.SessionIdle})
			status.State = bot.StateStopped
			return status
		},
	}}
	for _, c := range tests {
		t.Run(c.name, func(t *testing.T) {
			got := bot.AvailabilityOf(c.status(t), c.source)

			assert.Equal(t, c.reason, got.Reason)
			assert.Equal(t, c.reason == bot.AvailabilityAvailable, got.Available)
		})
	}
}

func TestProbeAvailable_PassesOnlyAnAvailableBotWithAFreshHeartbeat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	available := bot.Status{State: bot.StateRunning, Heartbeat: start, Bot: bot.BotRef{Name: "mira"},
		Availability: bot.Availability{Available: true, Reason: bot.AvailabilityAvailable, Since: start}}
	require.NoError(t, bot.WriteStatus(path, available))

	// The control: the available, fresh status passes, up to the freshness bound.
	require.NoError(t, bot.ProbeAvailable(path, start.Add(bot.Freshness)))

	require.ErrorIs(t, bot.ProbeAvailable(path, start.Add(bot.Freshness+time.Second)), bot.ErrNotRunning, "a stale heartbeat")

	waiting := available
	waiting.Availability = bot.Availability{Reason: bot.AvailabilityWaitingForGateway, Since: start}
	require.NoError(t, bot.WriteStatus(path, waiting))
	err := bot.ProbeAvailable(path, start)
	require.ErrorIs(t, err, bot.ErrNotAvailable)
	assert.ErrorContains(t, err, "WaitingForGateway", "the reason is named")
	require.NoError(t, bot.Probe(path, start), "control: the liveness probe still passes an unavailable bot")

	silent := available
	silent.Availability = bot.Availability{}
	require.NoError(t, bot.WriteStatus(path, silent))
	require.ErrorIs(t, bot.ProbeAvailable(path, start), bot.ErrNotAvailable, "a status of a process that states no availability")
}

func TestRun_WritesTheAvailabilityOfABotWithNoWorkspaceAndItsTimeOfLastChange(t *testing.T) {
	f := newFiles(t)
	writeFile(t, f.bot, mira)
	stop := runInBackground(t, options(f))
	require.Eventually(t, func() bool { return bot.Probe(f.status, time.Now()) == nil }, 5*time.Second, 10*time.Millisecond)

	first := readStatus(t, f.status)
	assert.Equal(t, bot.Availability{Reason: bot.AvailabilityNoWorkspace, Since: first.Availability.Since}, first.Availability)
	assert.False(t, first.Availability.Since.IsZero())
	require.Eventually(t, func() bool { return readStatus(t, f.status).Heartbeat.After(first.Heartbeat) }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, first.Availability.Since, readStatus(t, f.status).Availability.Since, "no change, so the time stays")

	require.NoError(t, stop())
	stopped := readStatus(t, f.status).Availability
	assert.Equal(t, bot.AvailabilityStopped, stopped.Reason)
	assert.True(t, stopped.Since.After(first.Availability.Since), "the change is dated")
}

func TestRun_WritesTheAvailabilityOfABotWithAWorkspaceByItsMessageSource(t *testing.T) {
	run := func(inbox string, want bot.AvailabilityReason) {
		p := startPlace(t)
		_, _, credential := p.bot()
		f := newFiles(t)
		writeFile(t, f.bot, miraWithAWorkspace)
		o := options(f)
		o.ConnectorURL, o.ConnectorTrustFile = p.url, filepath.Join(p.dir, reference.TrustFile)
		o.WorkspaceCredentialFile, o.InboxDir = credential, inbox
		stop := runInBackground(t, o)
		t.Cleanup(func() { require.NoError(t, stop()) })
		require.Eventually(t, func() bool { _, err := os.Stat(f.status); return err == nil }, 5*time.Second, 10*time.Millisecond)
		require.Eventually(t, func() bool { return readStatus(t, f.status).Availability.Reason == want },
			10*time.Second, 10*time.Millisecond, "the availability never named %s", want)
	}

	run("", bot.AvailabilityNoMessageSource)
	// The control: with an inbox the workspace's session is what decides, and the reference place's
	// adapter answers no interface 2.
	run(t.TempDir(), bot.AvailabilityAdapterUnavailable)
}
