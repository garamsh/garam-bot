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

func TestAStartKeepsWhatTheLastKept(t *testing.T) {
	f := newFixture(t)
	first := f.start(t)
	_, _, err := first.PutBinding("controller", binding("controller"), daemon.Precondition{})
	require.NoError(t, err)
	putBot(t, first, "mira", "controller", "Game Lead")
	putBot(t, first, "mira", "controller", "Art Director")
	_, err = first.SetStopped("mira", true)
	require.NoError(t, err)

	again := f.start(t)
	assert.Equal(t, first.Place().ID, again.Place().ID, "the place's id outlives a restart (PLACE-1)")
	entry := getBot(t, again, "mira")
	assert.Equal(t, v1alpha1.OriginAPI, entry.Origin, "an API object outlives a restart (DMN-4)")
	assert.Equal(t, "controller", entry.Owner)
	assert.True(t, entry.Stopped, "the stop flag outlives a restart (DMN-4)")
	object := objectOf(t, entry)
	assert.Equal(t, "Art Director", object.Spec.Persona.Role)
	assert.Equal(t, int64(2), object.Metadata.Generation, "the generation outlives a restart (DMN-1)")
	b, err := again.Binding("controller")
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.OriginAPI, b.Origin, "an API binding outlives a restart (DMN-4)")
}

func TestTheStateDirectoryIsTheDaemonsAlone(t *testing.T) {
	f := newFixture(t)
	f.opts.StateDir = filepath.Join(t.TempDir(), "made", "state")
	svc := f.start(t)
	putBot(t, svc, "mira", "", "Game Lead")

	dir, err := os.Stat(f.opts.StateDir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dir.Mode().Perm(), "the daemon makes its state directory its account's alone (DMN-4)")
	file, err := os.Stat(filepath.Join(f.opts.StateDir, "state.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), file.Mode().Perm(), "DMN-4")
}

func TestAStateDirectoryOthersMayReadIsRefused(t *testing.T) {
	f := newFixture(t)
	require.NoError(t, os.MkdirAll(f.opts.StateDir, 0o700))
	require.NoError(t, os.Chmod(f.opts.StateDir, 0o755))
	_, err := daemon.NewService(f.opts)
	assert.ErrorContains(t, err, "only the daemon's account may read it", "DMN-4")
	// Control: the same directory of mode 0700 is taken.
	require.NoError(t, os.Chmod(f.opts.StateDir, 0o700))
	_, err = daemon.NewService(f.opts)
	assert.NoError(t, err)
}

func TestNoRegistrationIsKept(t *testing.T) {
	f := newFixture(t)
	svc := f.start(t)
	const token = "registration-token-that-must-not-be-kept"
	reg, err := svc.CreateRegistration(v1alpha1.NewRegistration{Controller: "controller", Token: token})
	require.NoError(t, err)
	claimed, err := svc.Claim(reg.ID)
	require.NoError(t, err)
	require.Equal(t, token, claimed.Token)
	putBot(t, svc, "mira", "", "Game Lead")

	kept := f.kept(t)
	assert.NotContains(t, kept, token, "a registration's token is never written to disk (REG-6)")
	assert.NotContains(t, kept, reg.ID, "no registration is kept (REG-6)")
	// Control: the state file the assertions read holds what the place keeps.
	assert.Contains(t, kept, svc.Place().ID)
}

func TestAFileTakesThePlaceOfAKeptObjectAtStart(t *testing.T) {
	f := newFixture(t)
	putBot(t, f.start(t), "mira", "", "Game Lead")
	f.declare(t, "mira.yaml", bot("mira", "", "Art Director"))

	svc := f.start(t)
	entry := getBot(t, svc, "mira")
	assert.Equal(t, v1alpha1.OriginFile, entry.Origin, "the file wins at start (OBJ-6)")
	assert.Equal(t, "Art Director", objectOf(t, entry).Spec.Persona.Role)

	// The kept object is dropped, not hidden: with the file gone, a start holds no mira.
	require.NoError(t, os.Remove(filepath.Join(f.opts.DeclarationsDir, "mira.yaml")))
	_, err := f.start(t).Object(v1alpha1.KindBot, "mira")
	assert.ErrorIs(t, err, daemon.ErrNotFound, "OBJ-6")
}

func TestAWriteNotKeptIsUndone(t *testing.T) {
	f := newFixture(t)
	svc := f.start(t)
	putBot(t, svc, "mira", "", "Game Lead")
	require.NoError(t, os.Chmod(f.opts.StateDir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(f.opts.StateDir, 0o700) })

	_, _, err := svc.PutObject(v1alpha1.KindBot, "lena", bot("lena", "", "Game Lead"), daemon.Precondition{})
	assert.ErrorIs(t, err, daemon.ErrNotKept)
	_, err = svc.Object(v1alpha1.KindBot, "lena")
	assert.ErrorIs(t, err, daemon.ErrNotFound, "a create not kept is not held (DMN-4)")

	_, _, err = svc.PutObject(v1alpha1.KindBot, "mira", bot("mira", "", "Art Director"), daemon.Precondition{})
	assert.ErrorIs(t, err, daemon.ErrNotKept)
	assert.Equal(t, "Game Lead", objectOf(t, getBot(t, svc, "mira")).Spec.Persona.Role, "a replace not kept leaves the object as it was (DMN-4)")

	assert.ErrorIs(t, svc.DeleteObject(v1alpha1.KindBot, "mira", "", daemon.Precondition{}), daemon.ErrNotKept)
	getBot(t, svc, "mira")

	_, _, err = svc.PutBinding("controller", binding("controller"), daemon.Precondition{})
	assert.ErrorIs(t, err, daemon.ErrNotKept)
	_, err = svc.Binding("controller")
	assert.ErrorIs(t, err, daemon.ErrNotFound, "a binding not kept is not held (DMN-4)")

	// Control: once the directory takes writes, the same create is taken.
	require.NoError(t, os.Chmod(f.opts.StateDir, 0o700))
	_, _, err = svc.PutObject(v1alpha1.KindBot, "lena", bot("lena", "", "Game Lead"), daemon.Precondition{})
	assert.NoError(t, err)
}
