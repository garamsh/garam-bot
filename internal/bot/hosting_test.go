package bot_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/hosting/v1alpha1/reference"
	"github.com/garamsh/garam-bot/internal/bot"
)

// hostingFixture runs one of interface 9's reference subcommands in dir, and decodes what it prints
// into answer.
func hostingFixture(t *testing.T, dir string, answer any, args ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := reference.Main(context.Background(), append([]string{"--dir", dir}, args...), &stdout, &stderr)
	require.Zero(t, status, "%v: %s", args, stderr.String())
	if answer != nil {
		require.NoError(t, json.Unmarshal(stdout.Bytes(), answer))
	}
}

func TestService_RunsAndReportsTheBotsTheReferenceAssignsIt(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		reference.Main(ctx, []string{"--dir", dir, "serve"}, io.Discard, io.Discard)
	}()
	t.Cleanup(func() { cancel(); <-served })
	var url []byte
	require.Eventually(t, func() bool {
		var err error
		url, err = os.ReadFile(filepath.Join(dir, reference.URLFile))
		return err == nil && len(url) > 0
	}, 10*time.Second, 10*time.Millisecond)
	var started reference.InstanceAnswer
	hostingFixture(t, dir, &started, "host", "game-team", "--pc")
	var issued reference.CredentialAnswer
	hostingFixture(t, dir, &issued, "credential", started.Instance)
	f := newHostFiles(t)
	credential := filepath.Join(t.TempDir(), "credential")
	writeFile(t, credential, issued.Credential)

	o := options(files{status: f.status})
	o.BotFile = ""
	o.HostingURL = strings.TrimSpace(string(url))
	o.HostingTrustFile, o.HostingCredentialFile = filepath.Join(dir, reference.TrustFile), credential
	stop := runInBackground(t, o)
	waitHosting(t, f)

	hostingFixture(t, dir, nil, "assign", started.Instance, "mira", "--generation", "3")
	require.Eventually(t, func() bool {
		var got reference.AvailabilityAnswer
		hostingFixture(t, dir, &got, "availability", started.Instance, "mira")
		return got.ObservedGeneration == 3 && got.Reason != string(bot.AvailabilityStarting)
	}, 10*time.Second, 50*time.Millisecond, "REP-2")
	listed, ok := hosted(t, f, "mira")
	require.True(t, ok)
	assert.Equal(t, int64(3), listed.Generation)

	hostingFixture(t, dir, nil, "unassign", started.Instance, "mira")
	require.Eventually(t, func() bool { return len(readHost(t, f.status).Bots) == 0 }, eventually, tick)
	require.NoError(t, stop())
}

func TestService_RefusesAHostOfAnAssignmentItCannotRun(t *testing.T) {
	f := newHostFiles(t)
	base := options(files{status: f.status})
	base.BotFile, base.HostingURL = "", "https://hosting.test"
	base.HostingTrustFile, base.HostingCredentialFile = "ca.pem", "credential"
	for name, change := range map[string]func(o *bot.Options){
		"with a directory of Bots": func(o *bot.Options) { o.BotsDir = f.bots },
		"with a Bot file":          func(o *bot.Options) { o.BotFile = "bot.yaml" },
		"with a namespace":         func(o *bot.Options) { o.Namespace = "game-team" },
		"with a mailbox":           func(o *bot.Options) { o.MailboxURL = "https://mailbox.test" },
		"with a tool subject":      func(o *bot.Options) { o.ToolSubjectDir = f.bots },
		"with no trust":            func(o *bot.Options) { o.HostingTrustFile = "" },
		"with no credential":       func(o *bot.Options) { o.HostingCredentialFile = "" },
		"with no server":           func(o *bot.Options) { o.HostingURL = "" },
		"with a server not of TLS": func(o *bot.Options) { o.HostingURL = "http://hosting.test" },
		"with binding credentials and no server": func(o *bot.Options) {
			o.HostingURL, o.HostingTrustFile, o.HostingCredentialFile, o.BindingCredentialDir = "", "", "", f.bots
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := base
			change(&o)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			assert.Error(t, bot.NewService(o).Run(ctx))
		})
	}
}
