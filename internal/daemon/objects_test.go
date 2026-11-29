package daemon_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/garamsh/garam-bot/api/daemon/v1alpha1"
)

func TestTheGenerationMovesWithTheSpec(t *testing.T) {
	svc := newFixture(t).start(t)
	assert.Equal(t, int64(1), objectOf(t, putBot(t, svc, "mira", "", "Game Lead")).Metadata.Generation)
	assert.Equal(t, int64(1), objectOf(t, putBot(t, svc, "mira", "", "Game Lead")).Metadata.Generation,
		"a PUT of the same spec keeps the generation (DMN-1)")
	assert.Equal(t, int64(2), objectOf(t, putBot(t, svc, "mira", "", "Art Director")).Metadata.Generation,
		"a PUT of another spec moves it (DMN-1)")
}

func TestABotsAvailableIsWrittenForItsGeneration(t *testing.T) {
	svc := newFixture(t).start(t)
	putBot(t, svc, "mira", "", "Game Lead")
	object := objectOf(t, putBot(t, svc, "mira", "", "Art Director"))
	require.Len(t, object.Status.Conditions, 1)
	available := object.Status.Conditions[0]
	assert.Equal(t, "Available", available.Type)
	assert.Equal(t, "False", available.Status, "no host child runs the Bot yet")
	assert.Equal(t, int64(2), available.ObservedGeneration, "the condition is written for the spec it read (STA-1)")
	assert.Equal(t, int64(2), object.Status.ObservedGeneration, "STA-1")

	stopped, err := svc.SetStopped("mira", true)
	require.NoError(t, err)
	assert.Equal(t, v1alpha1.ReasonStopped, objectOf(t, stopped).Status.Conditions[0].Reason, "STOP-3")
	started, err := svc.SetStopped("mira", false)
	require.NoError(t, err)
	assert.NotEqual(t, v1alpha1.ReasonStopped, objectOf(t, started).Status.Conditions[0].Reason, "STOP-4")
}
