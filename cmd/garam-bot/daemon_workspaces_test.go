package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkspacesOf_RefusesSomeOfTheContainerProvidersFlags(t *testing.T) {
	images := map[string]string{"claude-code": fixtureImage}
	for name, cfg := range map[string]daemonConfig{
		"the engine alone": {containerHost: "unix:///engine.sock"},
		"no engine":        {helperImage: fixtureImage, workspaceImages: images},
		"no image":         {containerHost: "unix:///engine.sock", helperImage: fixtureImage},
	} {
		_, _, err := workspacesOf(cfg, "place")
		assert.ErrorContains(t, err, "are set together", name)
	}
	_, _, err := workspacesOf(daemonConfig{workspaceNetwork: true}, "place")
	assert.ErrorContains(t, err, "--workspace-network needs", "a network with no workspaces")
	// The control: with none of them the daemon links no provider.
	provider, closeProvider, err := workspacesOf(daemonConfig{}, "place")
	require.NoError(t, err)
	assert.Nil(t, provider)
	assert.NoError(t, closeProvider())
}
