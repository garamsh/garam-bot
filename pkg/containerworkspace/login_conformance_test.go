//go:build conformance

package containerworkspace_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/workspace/v1alpha1"
	"github.com/garamsh/garam-bot/pkg/containerworkspace"
)

// dummyCredentials stands where a login's file would: no test holds a real one.
const dummyCredentials = `{"dummy":"not a credential"}`

func loginProvider(t *testing.T, dir string) *containerworkspace.Provider {
	t.Helper()
	provider, err := containerworkspace.New(containerworkspace.Config{
		Host:        os.Getenv("CONTAINER_WORKSPACE_HOST"),
		Place:       "conformance-login",
		HelperImage: os.Getenv("CONTAINER_WORKSPACE_HELPER_IMAGE"),
		LoginDir:    dir,
		LoginImage:  os.Getenv("CONTAINER_WORKSPACE_CONFORMANCE_IMAGE"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Close() })

	return provider
}

// asRoot runs a shell script in a container of the root image with dir at /login: the test's own
// account can neither give a folder to the workspace's user nor read it afterwards.
func asRoot(ctx context.Context, t *testing.T, engine *client.Client, dir, script string) {
	t.Helper()
	created, err := engine.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config:     &container.Config{Image: os.Getenv("CONTAINER_WORKSPACE_ROOT_IMAGE"), Entrypoint: []string{"sh", "-ec", script}},
		HostConfig: &container.HostConfig{NetworkMode: "none", Mounts: []mount.Mount{{Type: mount.TypeBind, Source: dir, Target: "/login"}}},
	})
	require.NoError(t, err)
	defer func() {
		_, _ = engine.ContainerRemove(ctx, created.ID, client.ContainerRemoveOptions{Force: true})
	}()
	_, err = engine.ContainerStart(ctx, created.ID, client.ContainerStartOptions{})
	require.NoError(t, err)
	wait := engine.ContainerWait(ctx, created.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNotRunning})
	select {
	case res := <-wait.Result:
		require.Zero(t, res.StatusCode, script)
	case err := <-wait.Error:
		require.NoError(t, err)
	}
}

// TestLogin_AWorkspaceReadsTheReadOnlyFolderAndKeepsItsHome runs a login workspace against a folder
// made as docs/operations/daemon-linux.md has a user make it, for the image's user 65532.
func TestLogin_AWorkspaceReadsTheReadOnlyFolderAndKeepsItsHome(t *testing.T) {
	engineProvider(t) // skips where no engine run is set up
	opts := []client.Opt{client.FromEnv}
	if host := os.Getenv("CONTAINER_WORKSPACE_HOST"); host != "" {
		opts = append(opts, client.WithHost(host))
	}
	engine, err := client.New(opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close() })

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(dummyCredentials), 0o600))
	asRoot(t.Context(), t, engine, dir, "chown -R 65532:65532 /login && chmod 0700 /login")
	t.Cleanup(func() {
		asRoot(context.WithoutCancel(t.Context()), t, engine, dir, "chown -R "+owner()+" /login")
	})

	const name = "login"
	provider := loginProvider(t, dir)
	require.NoError(t, provider.Delete(t.Context(), name))
	t.Cleanup(func() { _ = provider.Delete(context.WithoutCancel(t.Context()), name) })
	spec := v1alpha1.Spec{Image: os.Getenv("CONTAINER_WORKSPACE_CONFORMANCE_IMAGE"), Resources: resources}
	_, _, err = provider.Create(t.Context(), name, spec)
	require.NoError(t, err)

	credentials := containerworkspace.LoginPath + "/.credentials.json"
	read, err := provider.ReadFile(t.Context(), name, credentials)
	require.NoError(t, err)
	assert.Equal(t, dummyCredentials, string(read))
	object := "garam-conformance-login-" + name
	inspected, err := engine.ContainerInspect(t.Context(), object, client.ContainerInspectOptions{})
	require.NoError(t, err)
	assert.Subset(t, inspected.Container.Config.Env, []string{
		"HOME=/workspace/.home",
		"CLAUDE_CONFIG_DIR=/workspace/.claude",
		containerworkspace.LoginTokenFileEnv + "=" + containerworkspace.LoginPath + "/" + containerworkspace.LoginTokenFile,
	})
	stat, err := engine.ContainerStatPath(t.Context(), object, client.ContainerStatPathOptions{Path: "/workspace/.home"})
	require.NoError(t, err)
	assert.True(t, stat.Stat.Mode.IsDir(), "HOME is a directory before anything writes it")

	// The mount is read-only: the daemon alone writes the place's login, so a write through the
	// workspace is refused and the folder holds what it held (ADR 0058 decision 4).
	require.Error(t, provider.WriteFile(t.Context(), name, credentials, []byte("refreshed")))
	read, err = provider.ReadFile(t.Context(), name, credentials)
	require.NoError(t, err)
	assert.Equal(t, dummyCredentials, string(read))

	require.NoError(t, provider.WriteFile(t.Context(), name, "/workspace/.home/kept", []byte("kept")))
	_, err = provider.Stop(t.Context(), name, time.Second)
	require.NoError(t, err)
	_, err = provider.Start(t.Context(), name)
	require.NoError(t, err)
	kept, err := provider.ReadFile(t.Context(), name, "/workspace/.home/kept")
	require.NoError(t, err)
	assert.Equal(t, "kept", string(kept))

	// The setting turned off takes the folder from the running workspace and refuses its start.
	off := loginProvider(t, "")
	require.NoError(t, off.CutOffLogins(t.Context()))
	stopped, err := off.Get(t.Context(), name)
	require.NoError(t, err)
	assert.NotEqual(t, v1alpha1.PhaseRunning, stopped.Status.Phase)
	_, err = off.Start(t.Context(), name)
	require.ErrorIs(t, err, v1alpha1.ErrConflict)
}

// owner is the test's own account, which the folder goes back to so that it can be removed.
func owner() string {
	return strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
}
