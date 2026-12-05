//go:build unix

package daemon_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

// The host child that serves a place is proven through the binary, in tests/. A child that cannot
// start is stood in for by a script, since the daemon gives the real one no flag that fails it.
func TestAHostChildThatFailsToStartLeavesItsReasonOnEveryBot(t *testing.T) {
	f := newFixture(t)
	f.opts.Now = time.Now
	svc := f.start(t)
	putBot(t, svc, "reviewer", "", "Reviews")
	directory := t.TempDir()
	child := filepath.Join(directory, "child")
	script := "#!/bin/sh\nwhile [ \"$1\" != --termination-log ]; do shift; done\n" +
		"printf 'BotInvalid: no such flag' >\"$2\"\nexit 1\n"
	require.NoError(t, os.WriteFile(child, []byte(script), 0o700))
	host := filepath.Join(directory, "host")
	runner, err := daemon.NewHostRunner(svc, daemon.HostRunnerOptions{
		Executable: child, Dir: host, InboxDir: filepath.Join(directory, "inbox"), Output: io.Discard, Logger: f.opts.Logger,
	})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		runner.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-ran
	})

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		condition := objectOf(t, getBot(t, svc, "reviewer")).Status.Conditions[0]
		assert.Equal(c, "BotInvalid", condition.Reason)
		assert.Equal(c, "no such flag", condition.Message)
		assert.Equal(c, v1alpha1.HostFailed, svc.Place().Host.State)
	}, 10*time.Second, 20*time.Millisecond)
	for _, name := range []string{"trust.pem", "credential"} {
		info, err := os.Stat(filepath.Join(host, name))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), name)
	}
}
