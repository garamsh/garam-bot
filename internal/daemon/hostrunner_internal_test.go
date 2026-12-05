//go:build unix

package daemon

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	workspace "github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/api/workspace/v1alpha1/workspacefake"
)

// childRunner is a runner over a place with no Bot, whose host child is a shell script that runs
// body once it has made the file the second answer names.
func childRunner(t *testing.T, body string, workspaces *WorkspaceProvider) (*hostRunner, string) {
	t.Helper()
	dir := t.TempDir()
	logger := slog.New(slog.DiscardHandler)
	opts := Options{
		StateDir:        filepath.Join(dir, "state"),
		DeclarationsDir: filepath.Join(dir, "declarations"),
		BindingsDir:     filepath.Join(dir, "bindings"),
		Logger:          logger,
		Now:             time.Now,
	}
	require.NoError(t, os.MkdirAll(opts.DeclarationsDir, 0o700))
	require.NoError(t, os.MkdirAll(opts.BindingsDir, 0o700))
	svc, err := NewService(opts)
	require.NoError(t, err)
	child, ready := filepath.Join(dir, "child"), filepath.Join(dir, "ready")
	require.NoError(t, os.WriteFile(child, []byte("#!/bin/sh\n"+": >'"+ready+"'\n"+body+"\n"), 0o700))
	runner, err := NewHostRunner(svc, HostRunnerOptions{
		Executable: child, Dir: filepath.Join(dir, "host"), InboxDir: filepath.Join(dir, "inbox"),
		Output: io.Discard, Logger: logger, Workspaces: workspaces,
	})
	require.NoError(t, err)
	return runner.(*hostRunner), ready
}

// run runs the runner until the answered stop, which returns once the runner has.
func run(t *testing.T, r *hostRunner) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		r.Run(ctx)
	}()
	stop = func() {
		cancel()
		<-ran
	}
	t.Cleanup(stop)
	return stop
}

func awaitFile(t *testing.T, path string) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, err := os.Stat(path)
		return err == nil
	}, 10*time.Second, 10*time.Millisecond)
}

func TestTheHostRunnerReplacesBothOfItsChildsCredentialsAsTheyAge(t *testing.T) {
	r, ready := childRunner(t, "exec sleep 60", &WorkspaceProvider{
		Name: "container", Provider: workspacefake.New(workspace.Capabilities{}), Images: map[string]string{},
	})
	require.Equal(t, 20*time.Minute, r.credentialEvery)
	r.credentialEvery, r.credentialCheck = 100*time.Millisecond, 10*time.Millisecond
	run(t, r)
	awaitFile(t, ready)
	read := func(name string) string {
		data, err := os.ReadFile(r.file(name))
		require.NoError(t, err)
		return string(data)
	}
	hosting, workspace := read("credential"), read("workspace-credential")

	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.NotEqual(c, hosting, read("credential"))
		assert.NotEqual(c, workspace, read("workspace-credential"))
	}, 5*time.Second, 20*time.Millisecond)
}

func TestTheHostRunnerKillsAChildThatOutlivesItsStopGrace(t *testing.T) {
	// A signal a shell ignores stays ignored in the program it becomes.
	r, ready := childRunner(t, "", nil)
	require.Equal(t, 15*time.Second, r.stopGrace)
	require.NoError(t, os.WriteFile(r.opts.Executable,
		[]byte("#!/bin/sh\ntrap '' TERM\n: >'"+ready+"'\nexec sleep 30\n"), 0o700))
	r.stopGrace = 500 * time.Millisecond
	stop := run(t, r)
	awaitFile(t, ready)

	started := time.Now()
	stop()

	took := time.Since(started)
	assert.GreaterOrEqual(t, took, r.stopGrace, "the child is given its grace")
	assert.Less(t, took, 10*time.Second, "the child is killed after it")
}
