//go:build conformance

package loginrun

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/internal/daemon"
)

// standInLogin is a stand-in for `claude setup-token` in a real terminal: it prints the address as a
// hyperlink with its words apart by cursor moves, as 2.1.329 does, reads the code from the terminal,
// and prints the token on a line of its own, in a colour.
func standInLogin(token string) []string {
	return []string{"/bin/sh", "-c", `printf '\033[2GBrowser\033[10Gdidn'"'"'t\033[17Gopen?\r\n'
printf '\033]8;id=x;https://login.example/authorize?code=1\007\033[38;5;246mhttps://login.example/authorize?code=1\033[39m\033]8;;\007\r\n'
printf '\033[2GPaste\033[8Gcode\033[13Ghere\r\n'
read code
printf '\033[2GYour\033[7GOAuth\033[13Gtoken:\r\n\033[2G\033[38;5;220m%s\033[39m\r\n' '` + token + `'
printf '\033[2G\033[2mStore\033[8Gthis\033[13Gtoken\033[19Gsecurely.\033[22m\r\n'`}
}

// realToken is of the shape a long-lived token is.
var realToken = "sk-ant-oat01-" + strings.Repeat("Rt9_-", 19)

// TestLoginRun_ARealContainerSignsInAndWritesTheStore runs the real runner against a real engine and
// a stand-in harness in a real terminal: the run prints an address and a token, the authenticated
// call takes it, and the store gains the token, which the store's own check then reads with the same
// digest. It is skipped where LOGINRUN_IMAGE names no stand-in harness image.
//
// LOGINRUN_IMAGE=alpine:latest go test -tags conformance ./internal/daemon/loginrun/ -run TestLoginRun_ARealContainer -v
func TestLoginRun_ARealContainerSignsInAndWritesTheStore(t *testing.T) {
	image, store := realStore(t)
	runner, err := New(Config{
		Harness: "fake", Image: image, Store: store,
		LoginCommand:  standInLogin(realToken),
		VerifyCommand: `test "$CLAUDE_CODE_OAUTH_TOKEN" = '` + realToken + `' && echo '{"type":"result","is_error":false,"result":"OK"}'`,
	})
	require.NoError(t, err)

	before, err := runner.Check(context.Background())
	require.NoError(t, err)
	require.Equal(t, daemon.TokenNone, before.Token, "the store starts empty")

	run, err := runner.SignIn(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "https://login.example/authorize?code=1", run.URL(), "LOGIN-5")

	digest, err := run.Code("the-code")
	require.NoError(t, err, "the token verified and the store written (LOGIN-4, LOGIN-6)")
	assert.Equal(t, Digest(realToken), digest)

	// The store holds the token alone, as the harness image's uid (LOGIN-4, ADR 0058). The test's own
	// account cannot read a 0600 file of another uid.
	assert.Equal(t, realToken, readAsRoot(t, image, store, tokenName), "the token reached the store whole")

	// The store's own check reads it with the digest the session answered, and the store's token
	// verifies with the provider (LOGIN-2).
	after, err := runner.Check(context.Background())
	require.NoError(t, err)
	assert.Equal(t, daemon.LoginFinding{Token: daemon.TokenPresent, Digest: digest}, after)
	verified, err := runner.Verify(context.Background())
	require.NoError(t, err)
	assert.Equal(t, daemon.VerdictVerified, verified.Verdict)
}

// TestLoginRun_ARealContainerLeavesTheStoreWhenTheProviderRefuses runs the same stand-in, whose
// provider refuses the token, and holds that the store is left as it was (LOGIN-4).
func TestLoginRun_ARealContainerLeavesTheStoreWhenTheProviderRefuses(t *testing.T) {
	image, store := realStore(t)
	before := "the-old-token\n"
	require.NoError(t, os.WriteFile(filepath.Join(store, tokenName), []byte(before), 0o644))

	runner, err := New(Config{
		Harness: "fake", Image: image, Store: store,
		LoginCommand:  standInLogin(realToken),
		VerifyCommand: `echo '{"type":"result","is_error":true,"api_error_status":401,"api_error_type":"authentication_error"}'; exit 1`,
	})
	require.NoError(t, err)

	// A store that holds no token of the harness's shape is malformed (LOGIN-2).
	finding, err := runner.Check(context.Background())
	require.NoError(t, err)
	assert.Equal(t, daemon.TokenMalformed, finding.Token)

	run, err := runner.SignIn(context.Background())
	require.NoError(t, err)
	_, err = run.Code("the-code")
	assert.Error(t, err, "a token the provider refuses fails the session")
	assert.Equal(t, before, readAsRoot(t, image, store, tokenName), "a session that fails leaves the store as it was (LOGIN-4)")
}

// TestLoginRun_ARealTerminalIsWiderThanAToken holds that the sign-in's terminal, as the engine
// gives it to the harness, is consoleWidth columns, so the harness wraps neither the address nor the
// token (LOGIN-4, LOGIN-5).
func TestLoginRun_ARealTerminalIsWiderThanAToken(t *testing.T) {
	image, _ := realStore(t)
	runner, err := New(Config{Harness: "fake", Image: image, Store: t.TempDir()})
	require.NoError(t, err)
	h := runner.(*harness)
	proc, err := h.engine.start(context.Background(), spec{
		image: image, user: harnessUser, tty: true, noLog: true,
		command: []string{"/bin/sh", "-c", "sleep 1; stty size"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = proc.end() })
	out, err := io.ReadAll(proc.output())
	require.NoError(t, err)
	assert.Equal(t, "50 1000", strings.TrimSpace(string(out)), "the terminal the harness sees")
}

// realStore is the stand-in image and a store folder for it. The store is the harness image's uid's
// in production, and this test's own account cannot give it away; it is world-writable here so the
// stand-in can read and write it (a real store is 0700 and 65532-owned).
func realStore(t *testing.T) (image, store string) {
	t.Helper()
	image = os.Getenv("LOGINRUN_IMAGE")
	if image == "" {
		t.Skip("LOGINRUN_IMAGE names the stand-in harness image")
	}
	store = filepath.Join(t.TempDir(), "store")
	require.NoError(t, os.MkdirAll(store, 0o700))
	require.NoError(t, os.Chmod(store, 0o777))
	return image, store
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
