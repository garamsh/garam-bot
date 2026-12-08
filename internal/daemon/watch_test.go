package daemon_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	"github.com/garamsh/garam-bot/internal/daemon"
)

func TestADeletionIsForgottenAfterTenMinutes(t *testing.T) {
	f := newFixture(t)
	svc := f.start(t)
	putBot(t, svc, "mira", "", "Game Lead")
	before := svc.State(false).Cursor
	require.NoError(t, svc.DeleteObject(v1alpha1.KindBot, "mira", "", daemon.Precondition{}))
	after := svc.State(false).Cursor

	f.clock.Add(9 * time.Minute)
	changes, err := svc.Changes(context.Background(), before, 0, false)
	require.NoError(t, err, "a deletion is answered for 10 minutes (WATCH-6)")
	require.Len(t, changes.Changes, 1)
	assert.True(t, changes.Changes[0].Deleted)

	f.clock.Add(2 * time.Minute)
	_, err = svc.Changes(context.Background(), before, 0, false)
	assert.ErrorIs(t, err, daemon.ErrCursorExpired, "a cursor older than a forgotten deletion is refused (WATCH-5)")
	// Control: a cursor that already saw the deletion is taken.
	_, err = svc.Changes(context.Background(), after, 0, false)
	assert.NoError(t, err)
}

func TestAPendingRegistrationExpiresThenGoes(t *testing.T) {
	f := newFixture(t)
	svc := f.start(t)
	reg, err := svc.CreateRegistration(v1alpha1.NewRegistration{Controller: "controller", Token: "token"})
	require.NoError(t, err)

	f.clock.Add(59 * time.Minute)
	got, err := svc.Registration(reg.ID)
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.RegistrationPending, got.State)

	f.clock.Add(2 * time.Minute)
	got, err = svc.Registration(reg.ID)
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.RegistrationExpired, got.State, "a registration Pending past an hour expires (REG-3)")
	_, err = svc.Claim(reg.ID)
	assert.Error(t, err, "an expired registration is not claimed (REG-3)")

	f.clock.Add(25 * time.Hour)
	_, err = svc.Registration(reg.ID)
	assert.ErrorIs(t, err, daemon.ErrNotFound, "an ended registration goes after a day")
}
