package main_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	garambot "github.com/garamsh/garam-bot/cmd/garam-bot"
	"github.com/garamsh/garam-bot/internal/bot"
)

// hostOfSeveral writes the status of a host of mira and ada, mira running and available, and returns its path.
func hostOfSeveral(t *testing.T, adaState string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "status.json")
	now := time.Now()
	data, err := json.Marshal(bot.HostStatus{State: bot.StateRunning, Heartbeat: now, Namespace: "game-team", Bots: []bot.HostedBot{
		{File: "ada.yaml", Name: "ada", State: adaState, Since: now},
		{File: "mira.yaml", Name: "mira", State: bot.PartRunning, Since: now},
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	mira, err := bot.BotStatusFile(path, "mira")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(mira), 0o755))
	require.NoError(t, bot.WriteStatus(mira, bot.Status{State: bot.StateRunning, Heartbeat: now, Bot: bot.BotRef{Name: "mira"},
		Availability: bot.Availability{Available: true, Reason: bot.AvailabilityAvailable, Since: now}}))
	return path
}

func TestProbeCommand_HostingExitsZeroOnlyOnceEveryBotRuns(t *testing.T) {
	path := hostOfSeveral(t, bot.PartStarting)

	out, err := probe(t, "--status-file", path, "--hosting")
	require.ErrorIs(t, err, bot.ErrNotHosting)
	assert.Contains(t, out, "ada", "the bot not yet running is named")
	_, err = probe(t, "--status-file", path)
	require.NoError(t, err, "control: the same host is alive")

	path = hostOfSeveral(t, bot.PartRunning)
	_, err = probe(t, "--status-file", path, "--hosting")
	require.NoError(t, err)
}

func TestProbeCommand_AvailableNamesTheBotOfAHostOfSeveral(t *testing.T) {
	path := hostOfSeveral(t, bot.PartRunning)

	_, err := probe(t, "--status-file", path, "--available")
	require.ErrorIs(t, err, bot.ErrBotNotNamed)
	_, err = probe(t, "--status-file", path, "--available", "--bot", "mira")
	require.NoError(t, err, "control: the bot named is available")
	_, err = probe(t, "--status-file", path, "--bot", "mira")
	require.Error(t, err, "--bot is a flag of --available")
	_, err = probe(t, "--status-file", path, "--available", "--bot", "mira", "--hosting")
	require.Error(t, err, "one probe at a time")
}

func TestStatusCommand_PrintsTheStatusOfTheBotNamed(t *testing.T) {
	path := hostOfSeveral(t, bot.PartRunning)
	root := garambot.NewRootCommand()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"status", "--status-file", path, "--bot", "mira"})

	require.NoError(t, root.Execute())

	var status bot.Status
	require.NoError(t, json.Unmarshal([]byte(out.String()), &status))
	assert.Equal(t, "mira", status.Bot.Name)
}

func TestSendCommand_WritesToTheInboxOfTheBotNamed(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "mira"), 0o770), "the bot's part makes its inbox")
	root := garambot.NewRootCommand()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SetIn(strings.NewReader("write the release notes"))
	root.SetArgs([]string{"send", "--inbox-dir", dir, "--bot", "mira", "task-1"})

	require.NoError(t, root.Execute())

	written, err := os.ReadFile(filepath.Join(dir, "mira", "task-1"))
	require.NoError(t, err)
	assert.Equal(t, "write the release notes", string(written))
}
