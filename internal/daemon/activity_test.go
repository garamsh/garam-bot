package daemon_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
	hosting "github.com/garamsh/garam-bot/api/hosting/v1alpha1"
)

func TestAStopAfterTheCurrentTaskThatTheDaemonDidNotOutliveIsComplete(t *testing.T) {
	f := newFixture(t)
	first := f.start(t)
	putBot(t, first, "reviewer", "", "Reviews")
	first.SetHost(v1alpha1.HostRunning, "child-1", "")
	require.NoError(t, first.ReportTask("child-1", "reviewer", "t-1", hosting.Task{Summary: "Review"}))
	pending, err := first.StopAfterCurrent("reviewer")
	require.NoError(t, err)
	// Control: the stop is pending, not complete, while the task is in hand.
	require.True(t, pending.Stopping)
	require.False(t, pending.Stopped)

	got := getBot(t, f.start(t), "reviewer")

	assert.True(t, got.Stopped)
	assert.False(t, got.Stopping)
}

func TestAFinishedTaskPastItsTimeIsNotAnsweredBeforeTheNextTick(t *testing.T) {
	f := newFixture(t)
	// Run, which ticks, is never started, so only the read itself can leave the task out.
	svc := f.start(t)
	putBot(t, svc, "reviewer", "", "Reviews")
	svc.SetHost(v1alpha1.HostRunning, "child-1", "")
	require.NoError(t, svc.ReportTask("child-1", "reviewer", "t-1", hosting.Task{Summary: "Review", Outcome: "done"}))
	// Control: it is answered within its time.
	f.clock.Add(v1alpha1.FinishedKept - time.Hour)
	held, err := svc.Activity("reviewer")
	require.NoError(t, err)
	require.Len(t, held.Finished, 1)

	f.clock.Add(2 * time.Hour)

	got, err := svc.Activity("reviewer")
	require.NoError(t, err)
	assert.Empty(t, got.Finished)
	assert.Empty(t, getBot(t, svc, "reviewer").Activity.Finished)
}
