package containerworkspace

import (
	"archive/tar"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loginProvider(t *testing.T, dir, image string) *Provider {
	t.Helper()
	p, err := New(Config{Host: "unix:///nonexistent.sock", Place: "test", HelperImage: helperImage, LoginDir: dir, LoginImage: image})
	require.NoError(t, err)
	t.Cleanup(func() { _ = p.Close() })

	return p
}

func TestNew_RefusesALoginFolderThatIsNotUsable(t *testing.T) {
	image := spec().Image
	for name, cfg := range map[string]Config{
		"a relative path":     {LoginDir: "login", LoginImage: image},
		"an unclean path":     {LoginDir: "/var/lib/../login", LoginImage: image},
		"the host's root":     {LoginDir: "/", LoginImage: image},
		"no image to give it": {LoginDir: "/var/lib/login"},
	} {
		cfg.Place, cfg.HelperImage = "test", helperImage
		_, err := New(cfg)
		assert.ErrorContains(t, err, "login folder", name)
	}
}

func TestContainerFor_GivesTheLoginImagesWorkspaceTheFolderAndAHomeOnItsData(t *testing.T) {
	s := spec()
	p := loginProvider(t, "/var/lib/login", s.Image)

	config, host, err := p.containerFor("ws", s, "none")

	require.NoError(t, err)
	// The store is named by path alone; the Bot's own writable CLAUDE_CONFIG_DIR holds its records
	// (ADR 0058 decision 4, LOGIN-7).
	assert.Equal(t, []string{
		"CLAUDE_CODE_OAUTH_TOKEN_FILE=/claude-login/oauth-token",
		"CLAUDE_CONFIG_DIR=/workspace/.claude",
		"HOME=/workspace/.home",
	}, config.Env)
	assert.Contains(t, host.Mounts, mount.Mount{Type: mount.TypeBind, Source: "/var/lib/login", Target: "/claude-login", ReadOnly: true}, "the store is read-only in every Bot (ADR 0058 decision 4)")
	assert.Equal(t, "/var/lib/login", config.Labels[labelLogin])
}

func TestContainerFor_GivesNoLoginToAnotherImageOrWithoutTheSetting(t *testing.T) {
	for name, p := range map[string]*Provider{
		"another image": loginProvider(t, "/var/lib/login", "registry.example/other"+digest),
		"no setting":    provider(t),
	} {
		config, host, err := p.containerFor("ws", spec(), "none")

		require.NoError(t, err)
		assert.Empty(t, config.Env, name)
		assert.Len(t, host.Mounts, 2, name)
		assert.NotContains(t, config.Labels, labelLogin, name)
	}
}

func TestContainerFor_KeepsWhatTheSpecSetsOverTheLoginsEnvironment(t *testing.T) {
	s := spec()
	s.Env = map[string]string{"HOME": "/elsewhere"}

	config, _, err := loginProvider(t, "/var/lib/login", s.Image).containerFor("ws", s, "none")

	require.NoError(t, err)
	assert.Equal(t, []string{
		"CLAUDE_CODE_OAUTH_TOKEN_FILE=/claude-login/oauth-token",
		"CLAUDE_CONFIG_DIR=/workspace/.claude",
		"HOME=/elsewhere",
	}, config.Env)
}

func TestDataDirArchive_HoldsTheDirectoriesBeneathTheDataDirectory(t *testing.T) {
	archive, err := dataDirArchive(homePath, configPath)
	require.NoError(t, err)

	r := tar.NewReader(archive)
	var names []string
	for h, err := r.Next(); err == nil; h, err = r.Next() {
		names = append(names, h.Name)
	}
	assert.Equal(t, []string{"workspace/", "workspace/.home/", "workspace/.claude/"}, names)
}

func TestRefuseLogin_PassesAWorkspaceWhoseFolderThePlaceStillNames(t *testing.T) {
	// The engine is never reached: a stale folder would be stopped through it.
	p := loginProvider(t, "/var/lib/login", spec().Image)

	for name, labels := range map[string]map[string]string{
		"the same folder": {labelLogin: "/var/lib/login"},
		"no folder":       {},
	} {
		c := container.InspectResponse{Config: &container.Config{Labels: labels}}
		assert.NoError(t, p.refuseLogin(t.Context(), "ws", c), name)
	}
}
