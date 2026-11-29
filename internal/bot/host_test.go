package bot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/internal/bot"
)

// botFile is a Bot of the host's namespace with name and generation.
func botFile(name string, generation int) string {
	return fmt.Sprintf(`apiVersion: bot.garam.sh/v1alpha1
kind: Bot
metadata: {name: %s, namespace: game-team, generation: %d}
spec:
  persona: {role: Game Lead}
  agent: {harness: claude-code}
`, name, generation)
}

// hostFiles is a host of several's directories.
type hostFiles struct {
	bots, status, inbox string
}

func newHostFiles(t *testing.T) hostFiles {
	t.Helper()
	dir := t.TempDir()
	f := hostFiles{bots: filepath.Join(dir, "bots.d"), status: filepath.Join(dir, "run", "status.json"), inbox: filepath.Join(dir, "inbox")}
	require.NoError(t, os.MkdirAll(f.bots, 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(f.status), 0o755))
	return f
}

func hostOptions(f hostFiles) bot.Options {
	o := options(files{status: f.status})
	o.BotFile, o.BotsDir, o.Namespace, o.InboxDir = "", f.bots, "game-team", f.inbox
	o.BotsInterval = 20 * time.Millisecond
	return o
}

func readHost(t *testing.T, path string) bot.HostStatus {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var status bot.HostStatus
	require.NoError(t, json.Unmarshal(data, &status))
	return status
}

// hosted is the hosted bot of file in the host's status, and whether it is listed.
func hosted(t *testing.T, f hostFiles, file string) (bot.HostedBot, bool) {
	t.Helper()
	for _, b := range readHost(t, f.status).Bots {
		if b.File == file {
			return b, true
		}
	}
	return bot.HostedBot{}, false
}

// botStatus is the hosted bot name's own status.
func botStatus(t *testing.T, f hostFiles, name string) bot.Status {
	t.Helper()
	path, err := bot.BotStatusFile(f.status, name)
	require.NoError(t, err)
	return readStatus(t, path)
}

func waitHosting(t *testing.T, f hostFiles) {
	t.Helper()
	require.Eventually(t, func() bool { return bot.ProbeHosting(f.status, time.Now()) == nil }, eventually, tick)
}

func TestHost_FollowsTheBotsDirectory(t *testing.T) {
	f := newHostFiles(t)
	writeFile(t, filepath.Join(f.bots, "mira.yaml"), botFile("mira", 1))
	writeFile(t, filepath.Join(f.bots, "ada.yaml"), botFile("ada", 1))
	stop := runInBackground(t, hostOptions(f))
	defer func() { require.NoError(t, stop()) }()
	waitHosting(t, f)
	assert.Equal(t, bot.BotRef{Namespace: "game-team", Name: "mira", Generation: 1}, botStatus(t, f, "mira").Bot)
	ada, _ := hosted(t, f, "ada.yaml")

	writeFile(t, filepath.Join(f.bots, "lin.yaml"), botFile("lin", 1))
	require.Eventually(t, func() bool {
		b, ok := hosted(t, f, "lin.yaml")
		return ok && b.State == bot.PartRunning
	}, eventually, tick, "a file added starts its bot")

	require.NoError(t, os.Remove(filepath.Join(f.bots, "mira.yaml")))
	require.Eventually(t, func() bool {
		_, ok := hosted(t, f, "mira.yaml")
		return !ok
	}, eventually, tick, "a file removed stops its bot")
	assert.Equal(t, bot.StateStopped, botStatus(t, f, "mira").State, "a removed bot stops as SIGTERM stops a host of one")

	writeFile(t, filepath.Join(f.bots, "lin.yaml"), botFile("lin", 2))
	require.Eventually(t, func() bool {
		b, _ := hosted(t, f, "lin.yaml")
		return b.Generation == 2 && b.State == bot.PartRunning && botStatus(t, f, "lin").Bot.Generation == 2
	}, eventually, tick, "a changed generation restarts its bot")

	// Control: the bot whose file stayed as it was kept its part throughout.
	after, _ := hosted(t, f, "ada.yaml")
	assert.Equal(t, bot.PartRunning, after.State)
	assert.Equal(t, ada.Since, after.Since, "the other bots keep running")
}

func TestHost_GivesEachPartAKeyOfItsOwn(t *testing.T) {
	f := newHostFiles(t)
	c := newConnector(t)
	writeFile(t, filepath.Join(f.bots, "mira.yaml"), botFile("mira", 1))
	writeFile(t, filepath.Join(f.bots, "ada.yaml"), botFile("ada", 1))
	o := hostOptions(f)
	o.ConnectorURL, o.ConnectorTrustFile, o.CredentialFile = c.server.URL, c.trust, c.credential
	stop := runInBackground(t, o)
	defer func() { require.NoError(t, stop()) }()
	waitHosting(t, f)

	for _, name := range []string{"mira", "ada"} {
		require.Eventually(t, func() bool {
			token := botStatus(t, f, name).Token
			return token != nil && !token.ObtainedAt.IsZero()
		}, eventually, tick, "%s obtains a token of its own", name)
	}
	assert.Len(t, c.keys(), 2, "two hosted bots hold two keys, so a token is bound to one of them (KEY-1)")
}

func TestHost_APartThatCannotStartLeavesTheOthersRunning(t *testing.T) {
	f := newHostFiles(t)
	writeFile(t, filepath.Join(f.bots, "mira.yaml"), botFile("mira", 1))
	stop := runInBackground(t, hostOptions(f))
	defer func() { require.NoError(t, stop()) }()
	waitHosting(t, f)
	mira, _ := hosted(t, f, "mira.yaml")

	writeFile(t, filepath.Join(f.bots, "broken.yaml"), "kind: Bot\n")
	writeFile(t, filepath.Join(f.bots, "other.yaml"), `apiVersion: bot.garam.sh/v1alpha1
kind: Bot
metadata: {name: ada, namespace: another-team}
spec:
  persona: {role: Game Lead}
  agent: {harness: claude-code}
`)
	writeFile(t, filepath.Join(f.bots, "twin.yaml"), botFile("mira", 1))
	for _, file := range []string{"broken.yaml", "other.yaml", "twin.yaml"} {
		require.Eventually(t, func() bool {
			b, ok := hosted(t, f, file)
			return ok && b.State == string(bot.ReasonBotInvalid)
		}, eventually, tick, "%s stays BotInvalid", file)
	}
	other, _ := hosted(t, f, "other.yaml")
	assert.Contains(t, other.Message, "another-team", "the host's status names a Bot of another namespace")

	assert.NoError(t, bot.Probe(f.status, time.Now()), "a part that fails to start leaves liveness as it was")
	assert.ErrorIs(t, bot.ProbeHosting(f.status, time.Now()), bot.ErrNotHosting, "readiness waits for every bot given")
	after, _ := hosted(t, f, "mira.yaml")
	assert.Equal(t, mira, after, "the other bot's part is unchanged")
	assert.Equal(t, bot.StateRunning, botStatus(t, f, "mira").State)

	// Control: once the files that cannot start are gone, the host is ready again.
	for _, file := range []string{"broken.yaml", "other.yaml", "twin.yaml"} {
		require.NoError(t, os.Remove(filepath.Join(f.bots, file)))
	}
	waitHosting(t, f)
}

func TestHost_GivesEachBotAnInboxOfItsOwn(t *testing.T) {
	f := newHostFiles(t)
	writeFile(t, filepath.Join(f.bots, "mira.yaml"), botFile("mira", 1))
	stop := runInBackground(t, hostOptions(f))
	defer func() { require.NoError(t, stop()) }()
	waitHosting(t, f)

	dir, err := bot.BotInboxDir(f.inbox, "mira")
	require.NoError(t, err)
	info, err := os.Stat(dir)
	require.NoError(t, err, "the part makes its inbox at <inbox-dir>/<name>")
	assert.True(t, info.IsDir())
	_, err = bot.BotInboxDir(f.inbox, "../mira")
	assert.Error(t, err, "a name no Bot holds reaches no path")
}

func TestHost_RefusesAConfigurationItCannotHost(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(o *bot.Options)
		// want is in the error the start fails with, and empty for the control, which starts.
		want string
	}{
		{name: "the control: a host of several starts", edit: func(*bot.Options) {}},
		{name: "a bot file beside the directory", want: "two sources", edit: func(o *bot.Options) { o.BotFile = "/bot.yaml" }},
		{name: "no namespace", want: "needs --namespace", edit: func(o *bot.Options) { o.Namespace = "" }},
		{name: "a namespace no Bot can hold", want: "Game Team", edit: func(o *bot.Options) { o.Namespace = "Game Team" }},
		{name: "a directory that is absent", want: "read --bots-dir", edit: func(o *bot.Options) { o.BotsDir += "-absent" }},
		{name: "one bot's mailbox", want: "--mailbox-url", edit: func(o *bot.Options) { o.BotGRN = "grn:acme/iam/bot/d1" }},
		{name: "one bot's tool subjects", want: "--tool-subject-dir", edit: func(o *bot.Options) { o.ToolSubjectDir = "/subjects" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHostFiles(t)
			o := hostOptions(f)
			tc.edit(&o)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err := bot.NewService(o).Run(ctx)
			if tc.want == "" {
				require.NoError(t, err)
				assert.Equal(t, bot.StateStopped, readHost(t, f.status).State)
				return
			}
			require.ErrorContains(t, err, tc.want)
			assert.Equal(t, bot.ReasonFailed, bot.ReasonOf(err))
			_, statErr := os.Stat(f.status)
			assert.ErrorIs(t, statErr, os.ErrNotExist, "a failed start writes no status")
		})
	}
}

func TestProbeBotAvailable_NeedsTheBotOfAHostOfSeveral(t *testing.T) {
	f := newHostFiles(t)
	now := time.Now()
	require.NoError(t, os.WriteFile(f.status, mustJSON(t, bot.HostStatus{State: bot.StateRunning, Heartbeat: now, Namespace: "game-team",
		Bots: []bot.HostedBot{{File: "mira.yaml", Name: "mira", State: bot.PartRunning, Since: now}}}), 0o600))
	path, err := bot.BotStatusFile(f.status, "mira")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, bot.WriteStatus(path, bot.Status{State: bot.StateRunning, Heartbeat: now, Bot: bot.BotRef{Name: "mira"},
		Availability: bot.Availability{Available: true, Reason: bot.AvailabilityAvailable, Since: now}}))

	assert.ErrorIs(t, bot.ProbeBotAvailable(f.status, "", now), bot.ErrBotNotNamed, "a host of several refuses --available without --bot")
	assert.NoError(t, bot.ProbeBotAvailable(f.status, "mira", now), "control: the bot named is answered from its own status")
	assert.ErrorIs(t, bot.ProbeBotAvailable(f.status, "ada", now), bot.ErrNotRunning, "a bot the host does not run")

	// A host of one answers for its one bot, named or not.
	require.NoError(t, bot.WriteStatus(f.status, bot.Status{State: bot.StateRunning, Heartbeat: now, Bot: bot.BotRef{Name: "mira"},
		Availability: bot.Availability{Available: true, Reason: bot.AvailabilityAvailable, Since: now}}))
	assert.NoError(t, bot.ProbeBotAvailable(f.status, "", now))
	assert.NoError(t, bot.ProbeBotAvailable(f.status, "mira", now))
	assert.ErrorIs(t, bot.ProbeBotAvailable(f.status, "ada", now), bot.ErrNotRunning)
	assert.NoError(t, bot.ProbeHosting(f.status, now), "a host of one that runs runs its one part")
}

// keys is the distinct thumbprints the connector bound tokens to.
func (c *connector) keys() map[string]bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := map[string]bool{}
	for _, thumbprint := range c.bound {
		keys[thumbprint] = true
	}
	return keys
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}
