package daemon_test

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/internal/daemon"
)

// parentVar names the directory of the test below where this binary is run as the daemon that test
// kills.
const parentVar = "GARAM_BOT_TEST_HOST_PARENT"

func TestAHostChildIsStoppedWhereItsDaemonIsKilled(t *testing.T) {
	if dir := os.Getenv(parentVar); dir != "" {
		runAsKilledDaemon(t, dir)
		return
	}
	dir := t.TempDir()
	started, stopped := filepath.Join(dir, "pid"), filepath.Join(dir, "stopped")
	script := "#!/bin/sh\ntrap ': >\"" + stopped + "\"; exit 0' TERM\n" +
		"echo $$ >'" + started + ".new'\nmv '" + started + ".new' '" + started + "'\n" +
		"while :; do sleep 0.1; done\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "child"), []byte(script), 0o700))
	parent := exec.Command(os.Args[0], "-test.run=^TestAHostChildIsStoppedWhereItsDaemonIsKilled$") //nolint:gosec // this binary
	parent.Env = append(os.Environ(), parentVar+"="+dir, "TMPDIR="+dir)
	require.NoError(t, parent.Start())
	t.Cleanup(func() {
		_ = parent.Process.Kill()
		_ = parent.Wait()
	})
	var child int
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		data, err := os.ReadFile(started)
		if !assert.NoError(c, err) {
			return
		}
		child, err = strconv.Atoi(strings.TrimSpace(string(data)))
		assert.NoError(c, err)
	}, 10*time.Second, 10*time.Millisecond)
	t.Cleanup(func() {
		// A child that was not stopped outlives the test otherwise.
		if _, err := os.Stat(stopped); err != nil {
			_ = syscall.Kill(child, syscall.SIGKILL)
		}
	})

	require.NoError(t, parent.Process.Kill())

	assert.Eventually(t, func() bool {
		_, err := os.Stat(stopped)
		return err == nil
	}, 5*time.Second, 10*time.Millisecond)
}

// runAsKilledDaemon keeps the host child in dir running until this process is killed.
func runAsKilledDaemon(t *testing.T, dir string) {
	f := newFixture(t)
	f.opts.Now = time.Now
	runner, err := daemon.NewHostRunner(f.start(t), daemon.HostRunnerOptions{
		Executable: filepath.Join(dir, "child"), Dir: filepath.Join(dir, "host"),
		InboxDir: filepath.Join(dir, "inbox"), Output: io.Discard, Logger: f.opts.Logger,
	})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	runner.Run(ctx)
}
