package daemon_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

func TestRescanFollowsTheDeclarationsDirectory(t *testing.T) {
	f := newFixture(t)
	f.declare(t, "mira.yaml", bot("mira", "", "Game Lead"))
	svc := f.start(t)

	entry := getBot(t, svc, "mira")
	assert.Equal(t, v1alpha1.OriginFile, entry.Origin, "a file of the directory is an object of origin file at start (DMN-5)")
	assert.Equal(t, int64(1), objectOf(t, entry).Metadata.Generation)

	f.declare(t, "mira.yaml", bot("mira", "", "Art Director"))
	svc.Rescan()
	changed := objectOf(t, getBot(t, svc, "mira"))
	assert.Equal(t, "Art Director", changed.Spec.Persona.Role, "a changed file changes its object (DMN-5)")
	assert.Equal(t, int64(2), changed.Metadata.Generation, "a changed spec moves the generation (DMN-1)")

	require.NoError(t, os.Remove(filepath.Join(f.opts.DeclarationsDir, "mira.yaml")))
	svc.Rescan()
	_, err := svc.Object(v1alpha1.KindBot, "mira")
	assert.ErrorIs(t, err, daemon.ErrNotFound, "a removed file removes its object (DMN-5)")
}

func TestRescanLeavesOutAFileThatFailsByName(t *testing.T) {
	f := newFixture(t)
	f.declare(t, "broken.yaml", []byte("kind: Bot\nspec: [not, a, spec]\n"))
	f.declare(t, "mira.yaml", bot("mira", "", "Game Lead"))
	svc := f.start(t)

	assert.Contains(t, f.logs.String(), `"file":"broken.yaml"`, "a file that fails is logged by name (DMN-5)")
	entries, err := svc.Objects("")
	require.NoError(t, err)
	assert.Len(t, entries, 1, "a file that fails is left out (DMN-5)")
	// Control: the other file of the same scan is admitted, and is not logged as failing.
	assert.Equal(t, v1alpha1.OriginFile, getBot(t, svc, "mira").Origin)
	assert.NotContains(t, f.logs.String(), `"file":"mira.yaml"`)
}

func TestRescanClearsTheStopFlagOfARemovedFile(t *testing.T) {
	f := newFixture(t)
	f.declare(t, "mira.yaml", bot("mira", "", "Game Lead"))
	svc := f.start(t)
	_, err := svc.SetStopped("mira", true)
	require.NoError(t, err)
	require.True(t, getBot(t, svc, "mira").Stopped)

	require.NoError(t, os.Remove(filepath.Join(f.opts.DeclarationsDir, "mira.yaml")))
	svc.Rescan()
	f.declare(t, "mira.yaml", bot("mira", "", "Game Lead"))
	svc.Rescan()
	assert.False(t, getBot(t, svc, "mira").Stopped, "a removed Bot's stop flag goes with it, as a DELETE's does (OBJ-8)")
}

func TestRescanFollowsTheBindingsDirectory(t *testing.T) {
	f := newFixture(t)
	svc := f.start(t)
	_, err := svc.Binding("controller")
	require.ErrorIs(t, err, daemon.ErrNotFound)

	require.NoError(t, os.WriteFile(filepath.Join(f.opts.BindingsDir, "controller.json"), []byte(`{"name":"controller","botTokenUrl":"https://controller.example/token","trust":"x"}`), 0o600))
	svc.Rescan()
	b, err := svc.Binding("controller")
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.OriginFile, b.Origin, "a binding file is a binding of origin file (BIND-3)")

	require.NoError(t, os.Remove(filepath.Join(f.opts.BindingsDir, "controller.json")))
	svc.Rescan()
	_, err = svc.Binding("controller")
	assert.ErrorIs(t, err, daemon.ErrNotFound, "a removed binding file removes its binding (BIND-3)")
}
