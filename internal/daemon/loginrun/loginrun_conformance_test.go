//go:build conformance

package loginrun

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLoginRun_ARealContainerSignsInAndWritesTheStore runs the real runner against a real engine and
// a stand-in harness: the run prints an address and a token, the check signs it in, and the store
// gains the token. It is skipped where LOGINRUN_IMAGE names no stand-in harness image.
//
// LOGINRUN_IMAGE=alpine:latest go test -tags conformance ./internal/daemon/loginrun/ -run TestLoginRun_ARealContainer -v
func TestLoginRun_ARealContainerSignsInAndWritesTheStore(t *testing.T) {
	image := os.Getenv("LOGINRUN_IMAGE")
	if image == "" {
		t.Skip("LOGINRUN_IMAGE names the stand-in harness image")
	}
	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	require.NoError(t, os.MkdirAll(store, 0o700))
	// The store is the harness image's uid's in production, and this test's own account cannot give
	// it away; it is world-writable here so the stand-in can read and write it (a real store is 0700
	// and 65532-owned).
	require.NoError(t, os.Chmod(store, 0o777))

	runner, err := New(Config{
		Harness: "fake", Image: image, Store: store, StateDir: filepath.Join(dir, "state"),
		LoginCommand: []string{"/bin/sh", "-c",
			"echo 'open https://login.example/authorize?code=1 to sign in'; read code; echo sk-ant-oat01-real-token"},
		CheckCommand: []string{"/bin/sh", "-c",
			`test -f /claude-login/.credentials.json && echo '{"loggedIn":true,"email":"person@example"}'`},
	})
	require.NoError(t, err)

	run, err := runner.SignIn(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://login.example/authorize?code=1", run.URL(), "LOGIN-5")

	account, ok := run.Code("the-code")
	require.True(t, ok, "the run's token verified and the store swapped (LOGIN-4, LOGIN-6)")
	assert.Equal(t, "person@example", account)

	// The store holds the credentials file the token was written as, as the harness image's uid
	// (LOGIN-4, ADR 0058). The test's own account cannot read a 0600 file of another uid.
	got := readAsRoot(t, image, store, ".credentials.json")
	assert.Contains(t, got, "sk-ant-oat01-real-token", "the token reached the store")
}

// TestLoginRun_ARealContainerLeavesTheStoreWhenTheCheckRefuses runs the same stand-in, whose check
// refuses, and holds that the store is left as it was (LOGIN-4).
func TestLoginRun_ARealContainerLeavesTheStoreWhenTheCheckRefuses(t *testing.T) {
	image := os.Getenv("LOGINRUN_IMAGE")
	if image == "" {
		t.Skip("LOGINRUN_IMAGE names the stand-in harness image")
	}
	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	require.NoError(t, os.MkdirAll(store, 0o700))
	require.NoError(t, os.Chmod(store, 0o777))
	before := `{"dummy":"unchanged"}`
	require.NoError(t, os.WriteFile(filepath.Join(store, ".credentials.json"), []byte(before), 0o644))

	runner, err := New(Config{
		Harness: "fake", Image: image, Store: store, StateDir: filepath.Join(dir, "state"),
		LoginCommand: []string{"/bin/sh", "-c", "echo https://login.example/authorize; read code; echo sk-ant-oat01-real-token"},
		CheckCommand: []string{"/bin/sh", "-c", `echo '{"loggedIn":false}'`},
	})
	require.NoError(t, err)
	run, err := runner.SignIn(context.Background())
	require.NoError(t, err)
	_, ok := run.Code("the-code")
	assert.False(t, ok, "a token the harness refuses fails the session")

	got := readAsRoot(t, image, store, ".credentials.json")
	assert.Equal(t, before, got, "a session that fails leaves the store as it was (LOGIN-4)")
}

// readAsRoot reads name under dir with a container running as root: the test's own account cannot
// read a 0600 file the harness image's uid owns.
func readAsRoot(t *testing.T, image, dir, name string) string {
	t.Helper()
	cli, err := client.New(client.FromEnv)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cli.Close() })
	created, err := cli.ContainerCreate(t.Context(), client.ContainerCreateOptions{
		Config:     &container.Config{Image: image, Cmd: []string{"cat", "/store/" + name}},
		HostConfig: &container.HostConfig{Mounts: []mount.Mount{{Type: mount.TypeBind, Source: dir, Target: "/store"}}},
	})
	require.NoError(t, err)
	defer func() {
		_, _ = cli.ContainerRemove(context.WithoutCancel(t.Context()), created.ID, client.ContainerRemoveOptions{Force: true})
	}()
	_, err = cli.ContainerStart(t.Context(), created.ID, client.ContainerStartOptions{})
	require.NoError(t, err)
	wait := cli.ContainerWait(t.Context(), created.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case res := <-wait.Result:
		require.Zero(t, res.StatusCode)
	case err := <-wait.Error:
		require.NoError(t, err)
	}
	logs, err := cli.ContainerLogs(t.Context(), created.ID, client.ContainerLogsOptions{ShowStdout: true})
	require.NoError(t, err)
	defer logs.Close()
	var out bytes.Buffer
	_, err = stdcopy.StdCopy(&out, io.Discard, logs)
	require.NoError(t, err)
	return out.String()
}
