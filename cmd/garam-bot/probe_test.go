package main_test

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	garambot "github.com/garamsh/garam-bot/cmd/garam-bot"
	"github.com/garamsh/garam-bot/internal/bot"
)

func probe(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := garambot.NewRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"probe"}, args...))
	err := root.Execute()

	return out.String(), err
}

func TestProbeCommand_AvailableExitsZeroOnlyWhileTheBotIsAvailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	now := time.Now()
	status := bot.Status{State: bot.StateRunning, Heartbeat: now, Bot: bot.BotRef{Name: "mira"},
		Availability: bot.Availability{Reason: bot.AvailabilityWaitingForGateway, Since: now}}
	require.NoError(t, bot.WriteStatus(path, status))

	out, err := probe(t, "--status-file", path, "--available")
	require.ErrorIs(t, err, bot.ErrNotAvailable)
	assert.Contains(t, out, "WaitingForGateway", "the reason is printed")
	_, err = probe(t, "--status-file", path)
	require.NoError(t, err, "control: without the flag the same status is alive")

	status.Availability = bot.Availability{Available: true, Reason: bot.AvailabilityAvailable, Since: now}
	require.NoError(t, bot.WriteStatus(path, status))
	_, err = probe(t, "--status-file", path, "--available")
	require.NoError(t, err)

	status.Heartbeat = now.Add(-bot.Freshness - time.Second)
	require.NoError(t, bot.WriteStatus(path, status))
	_, err = probe(t, "--status-file", path, "--available")
	require.ErrorIs(t, err, bot.ErrNotRunning, "an available status with a stale heartbeat")
}
